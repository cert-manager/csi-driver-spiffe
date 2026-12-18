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

package driver

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/pem"
	"net/url"
	"testing"

	"github.com/cert-manager/csi-lib/metadata"
)

func Test_KeyCurve(t *testing.T) {
	for name, want := range map[string]elliptic.Curve{
		"": elliptic.P256(), "P-256": elliptic.P256(), "P-384": elliptic.P384(), "P-521": elliptic.P521(),
	} {
		got, err := KeyCurve(name)
		if err != nil || got != want {
			t.Errorf("KeyCurve(%q) = %v, %v; want %v", name, got, err, want)
		}
	}
	for _, name := range []string{"P-224", "p-384", "secp384r1", "RSA", " "} {
		if _, err := KeyCurve(name); err == nil {
			t.Errorf("KeyCurve(%q) was accepted", name)
		}
	}
}

func Test_generatePrivateKey_UsesTheCurve(t *testing.T) {
	for name, curve := range map[string]elliptic.Curve{"nil is P-256": nil, "P-256": elliptic.P256(), "P-384": elliptic.P384(), "P-521": elliptic.P521()} {
		key, err := generatePrivateKey(curve)(metadata.Metadata{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		ec, ok := key.(*ecdsa.PrivateKey)
		if !ok {
			t.Fatalf("%s: key is %T, want *ecdsa.PrivateKey", name, key)
		}
		want := curve
		if want == nil {
			want = elliptic.P256()
		}
		if ec.Curve != want {
			t.Errorf("%s: key curve %s, want %s", name, ec.Curve.Params().Name, want.Params().Name)
		}
	}
}

// A request signed with a P-384 key is a valid SPIFFE request that carries the P-384 public key.
func Test_signRequest_P384(t *testing.T) {
	key, err := generatePrivateKey(elliptic.P384())(metadata.Metadata{})
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse("spiffe://example.test/ns/a/sa/b")
	csrPEM, err := signRequest(metadata.Metadata{}, key, &x509.CertificateRequest{URIs: []*url.URL{u}})
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(csrPEM)
	csr, err := x509.ParseCertificateRequest(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if err := csr.CheckSignature(); err != nil {
		t.Fatalf("signature: %v", err)
	}
	if pub, ok := csr.PublicKey.(*ecdsa.PublicKey); !ok || pub.Curve != elliptic.P384() {
		t.Fatalf("public key %T %v, want a P-384 key", csr.PublicKey, csr.PublicKey)
	}
}
