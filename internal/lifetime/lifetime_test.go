// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

package lifetime

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/gapdrill/gapdrill/internal/report"
)

var now = time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)

// certPEM returns a self-signed certificate that expires days after now.
func certPEM(t *testing.T, cn string, days int) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: cn},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(time.Duration(days) * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func meta(ns, name string, created time.Time, annotations map[string]string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Namespace: ns, Name: name, CreationTimestamp: metav1.NewTime(created), Annotations: annotations}
}

func cm(kind, ns, name string, spec map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "cert-manager.io/v1", "kind": kind, "spec": spec}}
	u.SetName(name)
	if ns != "" {
		u.SetNamespace(ns)
	}
	return u
}

func TestCollect(t *testing.T) {
	since := now.Add(-10 * time.Minute)
	helm := map[string]string{"meta.helm.sh/release-name": "web"}
	cs := fake.NewClientset(
		// Rendered by Helm, as genCA and genSignedCert do: only an upgrade
		// replaces it.
		&corev1.Secret{ObjectMeta: meta("web", "web-tls", now, helm), Type: corev1.SecretTypeTLS,
			Data: map[string][]byte{"tls.crt": certPEM(t, "web.web.svc", 365), "ca.crt": certPEM(t, "web-ca", 3650), "tls.key": []byte("key")}},
		// Issued by cert-manager with a self-signed issuer: renews offline.
		// Its ca.crt belongs to the issuer and isn't counted.
		&corev1.Secret{ObjectMeta: meta("web", "api-tls", now, map[string]string{"cert-manager.io/certificate-name": "api"}), Type: corev1.SecretTypeTLS,
			Data: map[string][]byte{"tls.crt": certPEM(t, "api", 90), "ca.crt": certPEM(t, "api", 90)}},
		// Issued by an ACME ClusterIssuer on the internet: the first to break.
		&corev1.Secret{ObjectMeta: meta("web", "public-tls", now, map[string]string{"cert-manager.io/certificate-name": "public"}), Type: corev1.SecretTypeTLS,
			Data: map[string][]byte{"tls.crt": certPEM(t, "web.example.org", 89)}},
		// Created at runtime by a controller that may renew it.
		&corev1.Secret{ObjectMeta: meta("web", "operator-certs", now, nil),
			Data: map[string][]byte{"tls.crt": certPEM(t, "operator", 30), "ca.crt": []byte("not a certificate")}},
		// The cluster's own, and anything from before the drill, don't count.
		&corev1.Secret{ObjectMeta: meta("kube-system", "system-tls", now, helm), Data: map[string][]byte{"tls.crt": certPEM(t, "system", 1)}},
		&corev1.Secret{ObjectMeta: meta("web", "old-tls", since.Add(-time.Hour), helm), Data: map[string][]byte{"tls.crt": certPEM(t, "old", 1)}},
		&admissionv1.ValidatingWebhookConfiguration{ObjectMeta: meta("", "web-validate", now, helm),
			Webhooks: []admissionv1.ValidatingWebhook{{Name: "validate.web.example", ClientConfig: admissionv1.WebhookClientConfig{CABundle: certPEM(t, "web-ca", 365)}}}},
		&admissionv1.MutatingWebhookConfiguration{ObjectMeta: meta("", "web-inject", now, map[string]string{"cert-manager.io/inject-ca-from": "web/api"}),
			Webhooks: []admissionv1.MutatingWebhook{{Name: "inject.web.example", ClientConfig: admissionv1.WebhookClientConfig{CABundle: certPEM(t, "api", 90)}}}},
	)
	apiService := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiregistration.k8s.io/v1", "kind": "APIService",
		"metadata": map[string]any{"name": "v1beta1.metrics.example", "creationTimestamp": now.Format(time.RFC3339), "annotations": map[string]any{"meta.helm.sh/release-name": "web"}},
		"spec":     map[string]any{"caBundle": base64.StdEncoding.EncodeToString(certPEM(t, "metrics-ca", 400)), "service": map[string]any{"name": "metrics"}},
	}}
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		apiServices: "APIServiceList", certificates: "CertificateList", issuers: "IssuerList", clusterIssuers: "ClusterIssuerList",
	},
		apiService,
		cm("Certificate", "web", "api", map[string]any{"issuerRef": map[string]any{"name": "self"}}),
		cm("Issuer", "web", "self", map[string]any{"selfSigned": map[string]any{}}),
		cm("Certificate", "web", "public", map[string]any{"issuerRef": map[string]any{"name": "letsencrypt", "kind": "ClusterIssuer"}}),
		cm("ClusterIssuer", "", "letsencrypt", map[string]any{"acme": map[string]any{"server": "https://acme-v02.api.letsencrypt.org/directory"}}),
	)

	l := Collect(t.Context(), cs, dyn, map[string]bool{"kube-system": true}, since, now)
	got := map[string]report.Renewal{}
	for _, c := range l.Certificates {
		got[c.Source] = c.Renewal
	}
	want := map[string]report.Renewal{
		"Secret web/web-tls (tls.crt)":                                               report.UpgradeOnly,
		"Secret web/web-tls (ca.crt)":                                                report.UpgradeOnly,
		"Secret web/api-tls (tls.crt)":                                               report.RenewsOffline,
		"Secret web/public-tls (tls.crt)":                                            report.NeedsInternet,
		"Secret web/operator-certs (tls.crt)":                                        report.RenewalUnknown,
		"ValidatingWebhookConfiguration web-validate (webhook validate.web.example)": report.UpgradeOnly,
		"MutatingWebhookConfiguration web-inject (webhook inject.web.example)":       report.RenewsOffline,
		"APIService v1beta1.metrics.example":                                         report.UpgradeOnly,
	}
	if len(got) != len(want) {
		t.Errorf("found %d certificates, want %d: %v", len(got), len(want), got)
	}
	for source, renewal := range want {
		if got[source] != renewal {
			t.Errorf("%s: renewal %q, want %q", source, got[source], renewal)
		}
	}
	// The ACME certificate expires first among those nothing renews offline.
	if l.LimitedBy == nil || l.LimitedBy.Source != "Secret web/public-tls (tls.crt)" || l.Days != 89 ||
		!strings.Contains(l.LimitedBy.Detail, "acme-v02.api.letsencrypt.org") {
		t.Errorf("limited by %+v, %d days", l.LimitedBy, l.Days)
	}
	for i := 1; i < len(l.Certificates); i++ {
		if l.Certificates[i].NotAfter.Before(l.Certificates[i-1].NotAfter) {
			t.Fatalf("certificates aren't sorted by expiry: %+v", l.Certificates)
		}
	}
}

func TestClassifyIssuer(t *testing.T) {
	for _, tc := range []struct {
		spec map[string]any
		want report.Renewal
	}{
		{map[string]any{"selfSigned": map[string]any{}}, report.RenewsOffline},
		{map[string]any{"ca": map[string]any{"secretName": "ca"}}, report.RenewsOffline},
		{map[string]any{"acme": map[string]any{"server": "https://acme.internal.svc/directory"}}, report.RenewsOffline},
		{map[string]any{"acme": map[string]any{"server": "https://acme-v02.api.letsencrypt.org/directory"}}, report.NeedsInternet},
		{map[string]any{"vault": map[string]any{"server": "https://vault.example"}}, report.RenewalUnknown},
	} {
		if got, _ := classifyIssuer("Issuer x", tc.spec); got != tc.want {
			t.Errorf("%v: %s, want %s", tc.spec, got, tc.want)
		}
	}
}

func TestUnknownCertManagerReferences(t *testing.T) {
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		certificates: "CertificateList", issuers: "IssuerList", clusterIssuers: "ClusterIssuerList",
	}, cm("Certificate", "web", "orphan", map[string]any{"issuerRef": map[string]any{"name": "gone"}}))
	r := &resolver{dyn: dyn}
	if renewal, detail := r.certManager(t.Context(), "web", "missing"); renewal != report.RenewalUnknown || !strings.Contains(detail, "not found") {
		t.Errorf("missing Certificate: %s, %s", renewal, detail)
	}
	if renewal, detail := r.certManager(t.Context(), "web", "orphan"); renewal != report.RenewalUnknown || !strings.Contains(detail, "Issuer gone not found") {
		t.Errorf("missing Issuer: %s, %s", renewal, detail)
	}
}
