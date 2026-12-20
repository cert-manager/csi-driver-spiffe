/*
Copyright 2026 The cert-manager Authors.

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

package runtimeconfig

import (
	"context"
	"testing"

	cmmeta "github.com/cert-manager/cert-manager/pkg/apis/meta/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// Test_ConfigMap_ChangeWhileNotWatching checks that the watcher applies the
// state of the ConfigMap each time it starts a watch. The watches in this test
// never deliver an event, so the watcher can only learn the state by listing.
func Test_ConfigMap_ChangeWhileNotWatching(t *testing.T) {
	static := Config{IssuerRef: cmmeta.IssuerReference{Name: "static", Kind: "ClusterIssuer", Group: "cert-manager.io"}}
	runtime := Config{IssuerRef: cmmeta.IssuerReference{Name: "runtime", Kind: "Issuer", Group: "example.com"}}

	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "runtime-config", Namespace: "cert-manager"},
		Data: map[string]string{
			issuerNameKey:  runtime.IssuerRef.Name,
			issuerKindKey:  runtime.IssuerRef.Kind,
			issuerGroupKey: runtime.IssuerRef.Group,
		},
	}

	watchers := make(chan *watch.FakeWatcher)
	k8sClient := fake.NewClientBuilder().
		WithObjects(cm).
		WithIndex(&corev1.ConfigMap{}, "metadata.name", func(o client.Object) []string { return []string{o.GetName()} }).
		WithInterceptorFuncs(interceptor.Funcs{
			Watch: func(ctx context.Context, _ client.WithWatch, _ client.ObjectList, _ ...client.ListOption) (watch.Interface, error) {
				w := watch.NewFake()
				select {
				case watchers <- w:
				case <-ctx.Done():
				}
				return w, nil
			},
		}).
		Build()

	c := NewConfigMap(t.Context(), k8sClient, cm.Name, cm.Namespace, static)

	firstWatch := <-watchers
	assert.Equal(t, runtime, c.Config(), "the ConfigMap exists when the first watch starts")

	require.NoError(t, k8sClient.Delete(t.Context(), cm))
	firstWatch.Stop()

	<-watchers
	assert.Equal(t, static, c.Config(), "the ConfigMap was deleted before the second watch started")

}
