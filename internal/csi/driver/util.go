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

package driver

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/asn1"
	"encoding/pem"
	"fmt"
	"time"

	cmpki "github.com/cert-manager/cert-manager/pkg/util/pki"
	"github.com/cert-manager/csi-lib/metadata"
)

// KeyCurve returns the elliptic curve named by name: "P-256", "P-384" or "P-521". An empty name is P-256, the default.
func KeyCurve(name string) (elliptic.Curve, error) {
	switch name {
	case "", "P-256":
		return elliptic.P256(), nil
	case "P-384":
		return elliptic.P384(), nil
	case "P-521":
		return elliptic.P521(), nil
	}
	return nil, fmt.Errorf("unsupported leaf key curve %q: want P-256, P-384 or P-521", name)
}

// generatePrivateKey returns a function that generates an ECDSA private key on curve (P-256 when nil), which is the
// only currently supported key type.
func generatePrivateKey(curve elliptic.Curve) func(metadata.Metadata) (crypto.PrivateKey, error) {
	if curve == nil {
		curve = elliptic.P256()
	}
	return func(_ metadata.Metadata) (crypto.PrivateKey, error) {
		return ecdsa.GenerateKey(curve, rand.Reader)
	}
}

// signRequest signs the given X.509 certificate request with the given key.
// RFC 5280 §4.2.1.6 requires the SAN extension to be critical when the subject
// is empty (as with SPIFFE SVIDs), but x509.CreateCertificateRequest never marks
// it so; we therefore marshal a critical SAN ourselves via cert-manager's
// MarshalSANs. A CSR carrying a subject is left to the stdlib (non-critical SAN),
// though SPIFFE SVIDs should never carry one.
func signRequest(_ metadata.Metadata, key crypto.PrivateKey, request *x509.CertificateRequest) ([]byte, error) {
	asn1Subject, err := asn1.Marshal(request.Subject.ToRDNSequence())
	if err != nil {
		return nil, err
	}

	if len(request.URIs) > 0 && cmpki.IsASN1SubjectEmpty(asn1Subject) {
		uriStrings := make([]string, len(request.URIs))
		for i, u := range request.URIs {
			uriStrings[i] = u.String()
		}
		sans := cmpki.GeneralNames{UniformResourceIdentifiers: uriStrings}
		// no subject, so MarshalSANs marks the SAN critical
		sanExt, err := cmpki.MarshalSANs(sans, false)
		if err != nil {
			return nil, err
		}
		request.ExtraExtensions = append(request.ExtraExtensions, sanExt)
		// Clear URIs to avoid a duplicate SAN extension from the stdlib.
		request.URIs = nil
	}

	csrDer, err := x509.CreateCertificateRequest(rand.Reader, request, key)
	if err != nil {
		return nil, err
	}

	return pem.EncodeToMemory(&pem.Block{
		Type:  "CERTIFICATE REQUEST",
		Bytes: csrDer,
	}), nil
}

// calculateNextIssuanceTime returns the time when the certificate should be
// renewed. This will be 2/3rds the duration of the leaf certificate's validity period.
func calculateNextIssuanceTime(chain []byte) (time.Time, error) {
	block, _ := pem.Decode(chain)

	crt, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}, fmt.Errorf("parsing issued certificate: %w", err)
	}

	// Renew once a certificate is 2/3rds of the way through its actual lifetime.
	actualDuration := crt.NotAfter.Sub(crt.NotBefore)

	renewBeforeNotAfter := actualDuration / 3

	return crt.NotAfter.Add(-renewBeforeNotAfter), nil
}
