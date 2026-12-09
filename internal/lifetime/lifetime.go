// Copyright The gapdrill Authors
// SPDX-License-Identifier: Apache-2.0

// Package lifetime finds the certificates a release created and how each is
// renewed, to tell how long the release can run offline.
package lifetime

import (
	"context"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/gapdrill/gapdrill/internal/report"
)

var (
	certificates   = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	issuers        = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "issuers"}
	clusterIssuers = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "clusterissuers"}
	apiServices    = schema.GroupVersionResource{Group: "apiregistration.k8s.io", Version: "v1", Resource: "apiservices"}
)

// Collect finds the certificates created at or after since, outside the
// skipped namespaces, in TLS-style Secrets, webhook configurations and
// APIServices, and computes the offline lifetime from now.
func Collect(ctx context.Context, cs kubernetes.Interface, dyn dynamic.Interface, skip map[string]bool, since, now time.Time) *report.OfflineLifetime {
	l := &report.OfflineLifetime{Certificates: []report.Certificate{}}
	r := &resolver{dyn: dyn}
	fresh := func(m metav1.Object) bool {
		return !skip[m.GetNamespace()] && !m.GetCreationTimestamp().Time.Before(since.Truncate(time.Second))
	}

	if secrets, err := cs.CoreV1().Secrets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{}); err != nil {
		l.Problems = append(l.Problems, fmt.Sprintf("list Secrets: %v", err))
	} else {
		for i := range secrets.Items {
			s := &secrets.Items[i]
			if !fresh(s) {
				continue
			}
			managed := s.Annotations["cert-manager.io/certificate-name"]
			keys := make([]string, 0, len(s.Data))
			for k := range s.Data {
				// cert-manager's ca.crt is its issuer's certificate, renewed with
				// the issuer; the issued certificate is tls.crt.
				if certKey(k) && (managed == "" || k == "tls.crt") {
					keys = append(keys, k)
				}
			}
			sort.Strings(keys)
			for _, k := range keys {
				cert, err := leaf(s.Data[k])
				if err != nil {
					continue // not a certificate after all
				}
				c := report.Certificate{Source: fmt.Sprintf("Secret %s/%s (%s)", s.Namespace, s.Name, k), Subject: cert.Subject.CommonName, NotAfter: cert.NotAfter}
				switch {
				case managed != "":
					c.Renewal, c.Detail = r.certManager(ctx, s.Namespace, managed)
				default:
					c.Renewal, c.Detail = renderedOrRuntime(s)
				}
				l.Certificates = append(l.Certificates, c)
			}
		}
	}

	add := func(kind string, obj metav1.Object, name string, bundle []byte) {
		if len(bundle) == 0 || !fresh(obj) {
			return
		}
		cert, err := leaf(bundle)
		if err != nil {
			l.Problems = append(l.Problems, fmt.Sprintf("%s %s: CA bundle: %v", kind, obj.GetName(), err))
			return
		}
		source := kind + " " + obj.GetName()
		if name != "" {
			source += " (webhook " + name + ")"
		}
		c := report.Certificate{Source: source, Subject: cert.Subject.CommonName, NotAfter: cert.NotAfter}
		if from := obj.GetAnnotations()["cert-manager.io/inject-ca-from"]; from != "" {
			ns, certName, _ := strings.Cut(from, "/")
			c.Renewal, c.Detail = r.certManager(ctx, ns, certName)
		} else {
			c.Renewal, c.Detail = renderedOrRuntime(obj)
		}
		l.Certificates = append(l.Certificates, c)
	}
	if hooks, err := cs.AdmissionregistrationV1().ValidatingWebhookConfigurations().List(ctx, metav1.ListOptions{}); err != nil {
		l.Problems = append(l.Problems, fmt.Sprintf("list ValidatingWebhookConfigurations: %v", err))
	} else {
		for i := range hooks.Items {
			h := &hooks.Items[i]
			for _, w := range h.Webhooks {
				add("ValidatingWebhookConfiguration", h, w.Name, w.ClientConfig.CABundle)
			}
		}
	}
	if hooks, err := cs.AdmissionregistrationV1().MutatingWebhookConfigurations().List(ctx, metav1.ListOptions{}); err != nil {
		l.Problems = append(l.Problems, fmt.Sprintf("list MutatingWebhookConfigurations: %v", err))
	} else {
		for i := range hooks.Items {
			h := &hooks.Items[i]
			for _, w := range h.Webhooks {
				add("MutatingWebhookConfiguration", h, w.Name, w.ClientConfig.CABundle)
			}
		}
	}
	if list, err := dyn.Resource(apiServices).List(ctx, metav1.ListOptions{}); err == nil {
		for i := range list.Items {
			a := &list.Items[i]
			raw, _, _ := unstructured.NestedString(a.Object, "spec", "caBundle")
			if raw == "" {
				continue
			}
			bundle, err := base64.StdEncoding.DecodeString(raw)
			if err != nil {
				l.Problems = append(l.Problems, fmt.Sprintf("APIService %s: CA bundle isn't base64", a.GetName()))
				continue
			}
			add("APIService", a, "", bundle)
		}
	}

	sort.SliceStable(l.Certificates, func(i, j int) bool { return l.Certificates[i].NotAfter.Before(l.Certificates[j].NotAfter) })
	for i := range l.Certificates {
		if c := l.Certificates[i]; c.LimitsLifetime() {
			l.LimitedBy = &c
			l.Days = max(0, int(c.NotAfter.Sub(now).Hours()/24))
			break
		}
	}
	return l
}

// certKey reports whether a Secret key conventionally holds a PEM
// certificate.
func certKey(k string) bool {
	return k == "tls.crt" || k == "ca.crt" || strings.HasSuffix(k, ".crt") || strings.HasSuffix(k, ".pem")
}

// leaf parses the first certificate in PEM data.
func leaf(data []byte) (*x509.Certificate, error) {
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			return nil, errors.New("no PEM certificate")
		}
		if block.Type == "CERTIFICATE" {
			return x509.ParseCertificate(block.Bytes)
		}
	}
}

// renderedOrRuntime classifies an object no cert-manager Certificate manages:
// Helm marks every object it renders, and nothing renews those but an
// upgrade.
func renderedOrRuntime(obj metav1.Object) (report.Renewal, string) {
	if release := obj.GetAnnotations()["meta.helm.sh/release-name"]; release != "" || obj.GetLabels()["app.kubernetes.io/managed-by"] == "Helm" {
		return report.UpgradeOnly, ""
	}
	return report.RenewalUnknown, "created at runtime"
}

type resolver struct {
	dyn dynamic.Interface
}

// certManager follows a cert-manager Certificate to its issuer, which
// decides whether renewal needs the internet.
func (r *resolver) certManager(ctx context.Context, ns, name string) (report.Renewal, string) {
	cert, err := r.dyn.Resource(certificates).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return report.RenewalUnknown, fmt.Sprintf("cert-manager Certificate %s/%s not found", ns, name)
	}
	issuer, _, _ := unstructured.NestedString(cert.Object, "spec", "issuerRef", "name")
	kind, _, _ := unstructured.NestedString(cert.Object, "spec", "issuerRef", "kind")
	var obj *unstructured.Unstructured
	switch kind {
	case "ClusterIssuer":
		obj, err = r.dyn.Resource(clusterIssuers).Get(ctx, issuer, metav1.GetOptions{})
	case "", "Issuer":
		kind = "Issuer"
		obj, err = r.dyn.Resource(issuers).Namespace(ns).Get(ctx, issuer, metav1.GetOptions{})
	default:
		return report.RenewalUnknown, fmt.Sprintf("cert-manager external issuer %s %s", kind, issuer)
	}
	if err != nil {
		return report.RenewalUnknown, fmt.Sprintf("cert-manager %s %s not found", kind, issuer)
	}
	spec, _, _ := unstructured.NestedMap(obj.Object, "spec")
	return classifyIssuer(kind+" "+issuer, spec)
}

// classifyIssuer decides from a cert-manager issuer's spec whether it can
// issue without the internet.
func classifyIssuer(name string, spec map[string]any) (report.Renewal, string) {
	switch {
	case spec["selfSigned"] != nil:
		return report.RenewsOffline, "cert-manager, self-signed " + name
	case spec["ca"] != nil:
		return report.RenewsOffline, "cert-manager, CA " + name
	case spec["acme"] != nil:
		server, _, _ := unstructured.NestedString(spec, "acme", "server")
		u, err := url.Parse(server)
		if err == nil && (strings.HasSuffix(u.Hostname(), ".svc") || strings.HasSuffix(u.Hostname(), ".cluster.local")) {
			return report.RenewsOffline, "cert-manager, ACME " + name + " inside the cluster"
		}
		host := server
		if err == nil && u.Hostname() != "" {
			host = u.Hostname()
		}
		return report.NeedsInternet, "cert-manager, ACME " + name + " at " + host
	}
	return report.RenewalUnknown, "cert-manager " + name + "; check that it issues without the internet"
}
