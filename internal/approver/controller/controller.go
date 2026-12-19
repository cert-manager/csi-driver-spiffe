/*
Copyright 2021 The cert-manager Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controller

import (
	"context"
	"os"

	apiutil "github.com/cert-manager/cert-manager/pkg/api/util"
	cmapi "github.com/cert-manager/cert-manager/pkg/apis/certmanager/v1"
	cmmeta "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	utilpki "github.com/cert-manager/cert-manager/pkg/util/pki"
	"github.com/go-logr/logr"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/cert-manager/csi-driver-spiffe/internal/annotations"
	"github.com/cert-manager/csi-driver-spiffe/internal/approver/evaluator"
	"github.com/cert-manager/csi-driver-spiffe/internal/csi/runtimeconfig"
)

type Options struct {
	// Evaluator will be used to evaluate whether CertificateRequests should be
	// Approved or Denied.
	Evaluator evaluator.Interface

	// Manager is a controller-runtime Manager that the Approver controller will
	// be registered against.
	Manager manager.Manager

	// RuntimeConfig provides the current runtime configuration, including the
	// issuer reference to use when creating CertificateRequests.
	RuntimeConfig runtimeconfig.Interface

	// AutoApproveNonSPIFFE enables the auto approval of non csi-driver-spiffe CertificateRequest resources. This allows
	// csi-driver-spiffe to act as a drop in replacement for the cert-manager approval controller.
	AutoApproveNonSPIFFE bool
}

// approver watches for CertificateRequests which have been created by the
// SPIFFE CSI driver and evaluates whether they should be approved or denied.
type approver struct {
	// log is logger for the approver controller.
	log logr.Logger

	// client is a client for interacting with the Kubernetes API.
	client client.Client

	// lister makes requests to the informer cache for getting and listing
	// objects.
	lister client.Reader

	// evaluator evaluates matched CertificateRequests for whether they should be
	// approved or denied.
	evaluator evaluator.Interface

	// runtimeConfig provides the current runtime configuration, including the
	// issuer reference to use when creating CertificateRequests.
	runtimeConfig runtimeconfig.Interface

	// autoApproveNonSPIFFE enables the auto approval of non csi-driver-spiffe CertificateRequest resources. This allows
	// csi-driver-spiffe to act as a drop in replacement for the cert-manager approval controller.
	autoApproveNonSPIFFE bool
}

// AddApprover will register the approver controller.
func AddApprover(ctx context.Context, log logr.Logger, opts Options) error {
	a := &approver{
		log:                  log.WithName("controller"),
		client:               opts.Manager.GetClient(),
		lister:               opts.Manager.GetCache(),
		evaluator:            opts.Evaluator,
		runtimeConfig:        opts.RuntimeConfig,
		autoApproveNonSPIFFE: opts.AutoApproveNonSPIFFE,
	}

	return ctrl.NewControllerManagedBy(opts.Manager).
		For(new(cmapi.CertificateRequest)).
		WithEventFilter(predicate.NewPredicateFuncs(func(obj client.Object) bool {
			var req cmapi.CertificateRequest
			err := a.lister.Get(ctx, client.ObjectKeyFromObject(obj), &req)
			if apierrors.IsNotFound(err) {
				// Ignore CertificateRequests that have been deleted.
				return false
			}

			// If an error happens here and we do nothing, we run the risk of not
			// processing CertificateRequests.
			// Exiting error is the safest option, as it will force a resync on all
			// CertificateRequests on start.
			if err != nil {
				a.log.Error(err, "failed to list all CertificateRequests, exiting error")
				os.Exit(1)
			}

			// Ignore requests that already have an Approved or Denied condition.
			if apiutil.CertificateRequestIsApproved(&req) || apiutil.CertificateRequestIsDenied(&req) {
				return false
			}

			// We expect that all csi-driver-spiffe certificates will have the identity
			// annotation, so check for its existence as a final filter
			_, annotationExists := req.ObjectMeta.Annotations[annotations.SPIFFEIdentityAnnnotationKey]

			// When auto-approval is enabled, also process annotation-absent requests
			// so they can be approved or denied based on their issuerRef.
			return annotationExists || a.autoApproveNonSPIFFE
		})).
		Complete(a)
}

// Reconcile is called when a CertificateRequest is synced which has been
// neither approved or denied yet, and matches the issuerRef configured.
func (a *approver) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	log := a.log.WithValues("namespace", req.NamespacedName.Namespace, "name", req.NamespacedName.Name)
	log.V(2).Info("syncing certificaterequest")
	defer log.V(2).Info("finished syncing certificaterequest")

	var cr cmapi.CertificateRequest
	if err := a.lister.Get(ctx, req.NamespacedName, &cr); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	// If the annotation is set we use the normal evaluation flow
	if _, annotationExists := cr.Annotations[annotations.SPIFFEIdentityAnnnotationKey]; annotationExists {
		// Deny annotated requests that target any other issuer. The evaluator
		// only checks the content of the request. Without this check, anyone
		// who can create CertificateRequests could add the annotation and have
		// this approver approve a request for an issuer that another approver
		// is meant to control.
		//
		// The driver and the approver learn about a runtime issuer change at
		// slightly different times, so a request from the driver may be denied
		// here just after a change. The driver treats a denial as a failed
		// attempt and retries with a new request.
		if cr.Spec.IssuerRef != a.runtimeConfig.Config().IssuerRef {
			log.Info("denying request: SPIFFE certificate request does not target the configured SPIFFE issuer")
			apiutil.SetCertificateRequestCondition(&cr, cmapi.CertificateRequestConditionDenied, cmmeta.ConditionTrue, "spiffe.csi.cert-manager.io", "Denied request: SPIFFE certificate request does not target the configured SPIFFE issuer")
			return ctrl.Result{}, a.client.Status().Update(ctx, &cr)
		}

		if err := a.evaluator.Evaluate(&cr); err != nil {
			log.Error(err, "denying request")
			apiutil.SetCertificateRequestCondition(&cr, cmapi.CertificateRequestConditionDenied, cmmeta.ConditionTrue, "spiffe.csi.cert-manager.io", "Denied request: "+err.Error())
			return ctrl.Result{}, a.client.Status().Update(ctx, &cr)
		}

		log.Info("approving request")
		apiutil.SetCertificateRequestCondition(&cr, cmapi.CertificateRequestConditionApproved, cmmeta.ConditionTrue, "spiffe.csi.cert-manager.io", "Approved request")
		return ctrl.Result{}, a.client.Status().Update(ctx, &cr)
	}

	// Deny unannotated requests that contain SPIFFE URI SANs to prevent
	// impersonating a SPIFFE identity via a non-SPIFFE issuer.
	if csr, err := utilpki.DecodeX509CertificateRequestBytes(cr.Spec.Request); err == nil {
		for _, uri := range csr.URIs {
			if uri.Scheme == "spiffe" {
				log.Info("denying request: non-SPIFFE certificate request contains SPIFFE URI SAN")
				apiutil.SetCertificateRequestCondition(&cr, cmapi.CertificateRequestConditionDenied, cmmeta.ConditionTrue, "spiffe.csi.cert-manager.io", "Denied request: non-SPIFFE certificate request contains SPIFFE URI SAN")
				return ctrl.Result{}, a.client.Status().Update(ctx, &cr)
			}
		}
	}

	// Deny unannotated requests that target the SPIFFE issuer to prevent
	// obtaining a SPIFFE certificate outside of the normal validation path.
	if cr.Spec.IssuerRef == a.runtimeConfig.Config().IssuerRef {
		log.Info("denying request: non-SPIFFE certificate targeting configured SPIFFE issuer")
		apiutil.SetCertificateRequestCondition(&cr, cmapi.CertificateRequestConditionDenied, cmmeta.ConditionTrue, "spiffe.csi.cert-manager.io", "Denied request: non-SPIFFE certificate targeting configured SPIFFE issuer")
		return ctrl.Result{}, a.client.Status().Update(ctx, &cr)
	}

	// Request is not for the spiffe issuer, auto approve
	log.Info("approving request")
	apiutil.SetCertificateRequestCondition(&cr, cmapi.CertificateRequestConditionApproved, cmmeta.ConditionTrue, "spiffe.csi.cert-manager.io", "Approved request")
	return ctrl.Result{}, a.client.Status().Update(ctx, &cr)
}
