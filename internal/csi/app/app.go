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

package app

import (
	"context"
	"fmt"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/cert-manager/csi-driver-spiffe/internal/csi/app/options"
	"github.com/cert-manager/csi-driver-spiffe/internal/csi/driver"
	"github.com/cert-manager/csi-driver-spiffe/internal/csi/rootca"
	"github.com/cert-manager/csi-driver-spiffe/internal/csi/runtimeconfig"
	"github.com/cert-manager/csi-driver-spiffe/internal/version"
)

const (
	helpOutput = "A cert-manager CSI driver for requesting SPIFFE certificates from cert-manager on behalf of the mounting Pod."
)

// NewCommand returns an new command instance of the CSI driver component of csi-driver-spiffe.
func NewCommand(ctx context.Context) *cobra.Command {
	opts := options.New()

	cmd := &cobra.Command{
		Use:   "csi-driver-spiffe",
		Short: helpOutput,
		Long:  helpOutput,
		PreRunE: func(cmd *cobra.Command, args []string) error {
			return opts.Complete()
		},

		RunE: func(cmd *cobra.Command, args []string) error {
			log := opts.Logr.WithName("main")
			log.Info("Starting driver", "version", version.VersionInfo())

			var rootCA rootca.Interface
			if len(opts.Volume.SourceCABundleFile) > 0 {
				log.Info("using CA root bundle", "filepath", opts.Volume.SourceCABundleFile)

				var err error
				rootCA, err = rootca.NewFile(ctx, opts.Logr, opts.Volume.SourceCABundleFile)
				if err != nil {
					return fmt.Errorf("failed to build root CA: %w", err)
				}
			} else {
				log.Info("propagating root CA bundle disabled")
			}

			// Store the logger in the context so that packages using
			// logr.FromContext can retrieve it.
			ctx = logr.NewContext(ctx, opts.Logr)

			var k8sClient client.WithWatch
			if opts.CertManager.IssuanceConfigMapName != "" {
				var err error
				k8sClient, err = client.NewWithWatch(opts.RestConfig, client.Options{})
				if err != nil {
					return fmt.Errorf("failed to build kubernetes watcher client: %w", err)
				}
			}

			rtConfig, err := runtimeconfig.New(ctx, k8sClient, runtimeconfig.Options{
				StaticConfig: runtimeconfig.Config{IssuerRef: opts.CertManager.IssuerRef},
				DynamicConfig: runtimeconfig.DynamicConfig{
					ConfigMapName:      opts.CertManager.IssuanceConfigMapName,
					ConfigMapNamespace: opts.CertManager.IssuanceConfigMapNamespace,
				},
			})
			if err != nil {
				return err
			}

			leafKeyCurve, err := driver.KeyCurve(opts.CertManager.LeafKeyCurve)
			if err != nil {
				return err
			}

			driver, err := driver.New(ctx, opts.Logr, driver.Options{
				LeafKeyCurve: leafKeyCurve,
				DriverName: opts.DriverName,
				NodeID:     opts.Driver.NodeID,
				Endpoint:   opts.Driver.Endpoint,
				DataRoot:   opts.Driver.DataRoot,

				RestConfig:                    opts.RestConfig,
				TrustDomain:                   opts.CertManager.TrustDomain,
				CertificateRequestAnnotations: opts.CertManager.CertificateRequestAnnotations,
				CertificateRequestDuration:    opts.CertManager.CertificateRequestDuration,

				CertificateFileName: opts.Volume.CertificateFileName,
				KeyFileName:         opts.Volume.KeyFileName,

				CAFileName:           opts.Volume.CAFileName,
				RootCAs:              rootCA,
				RuntimeConfig:        rtConfig,
				UseOwnServiceAccount: opts.Driver.UseOwnServiceAccount,
			})
			if err != nil {
				return err
			}

			log.Info("starting SPIFFE CSI driver...")

			return driver.Run(ctx)
		},
	}

	opts.Prepare(cmd)

	return cmd
}
