// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package tls

import (
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// CertManagerCertificateGVK is the GroupVersionKind for cert-manager.io/v1 Certificate.
var CertManagerCertificateGVK = schema.GroupVersionKind{
	Group:   "cert-manager.io",
	Version: "v1",
	Kind:    "Certificate",
}

// BuildCertManagerCertificate constructs a cert-manager.io/v1 Certificate as an unstructured object
// referencing a dedicated namespaced Issuer (never a shared ClusterIssuer per Plugin v2 §3.3),
// with an empty X.509 Common Name and ECDSA P-256 private key.
func BuildCertManagerCertificate(p *mmv2alpha1.MattermostPlugin) (*unstructured.Unstructured, error) {
	ref := p.Spec.TLS.CertManagerIssuerRef
	if ref == nil || ref.Name == "" {
		return nil, fmt.Errorf("tls.certManagerIssuerRef.name is required when tls.mode is cert-manager")
	}

	kind := ref.Kind
	if kind == "" {
		kind = "Issuer"
	}
	if strings.EqualFold(kind, "ClusterIssuer") {
		return nil, fmt.Errorf("tls.certManagerIssuerRef.kind ClusterIssuer is forbidden; use a dedicated namespaced Issuer (Plugin v2 §3.3)")
	}

	group := ref.Group
	if group == "" {
		group = "cert-manager.io"
	}

	rotateDays := p.Spec.TLS.RotateBeforeDays
	if rotateDays <= 0 {
		rotateDays = 30
	}

	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	secretName := mmv2alpha1.TLSSecretName(p.Spec.PluginID)
	san := mmv2alpha1.PluginSAN(p.Spec.PluginID, p.Namespace)

	cert := &unstructured.Unstructured{
		Object: map[string]interface{}{
			"apiVersion": "cert-manager.io/v1",
			"kind":       "Certificate",
			"metadata": map[string]interface{}{
				"name":      resName,
				"namespace": p.Namespace,
			},
			"spec": map[string]interface{}{
				"secretName":  secretName,
				"duration":    "2160h",
				"renewBefore": fmt.Sprintf("%dh", rotateDays*24),
				"dnsNames":    []interface{}{san},
				"usages":      []interface{}{"server auth", "client auth"},
				"privateKey": map[string]interface{}{
					"algorithm": "ECDSA",
					"size":      int64(256),
				},
				"issuerRef": map[string]interface{}{
					"name":  ref.Name,
					"kind":  kind,
					"group": group,
				},
			},
		},
	}
	cert.SetGroupVersionKind(CertManagerCertificateGVK)
	return cert, nil
}
