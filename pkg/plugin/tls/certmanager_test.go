// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package tls

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

func TestBuildCertManagerCertificate(t *testing.T) {
	p := &mmv2alpha1.MattermostPlugin{
		ObjectMeta: metav1.ObjectMeta{Name: "github", Namespace: "mattermost"},
		Spec: mmv2alpha1.MattermostPluginSpec{
			PluginID: "github",
			TLS: mmv2alpha1.PluginTLSSpec{
				Mode: mmv2alpha1.PluginTLSModeCertManager,
				CertManagerIssuerRef: &mmv2alpha1.CertManagerIssuerRef{
					Name: "mm-plugin-issuer",
					Kind: "ClusterIssuer",
				},
			},
		},
	}

	// Shared ClusterIssuer is forbidden per §3.3.
	_, err := BuildCertManagerCertificate(p)
	require.ErrorContains(t, err, "ClusterIssuer is forbidden")

	// Dedicated namespaced Issuer succeeds with empty CN and ECDSA P-256.
	p.Spec.TLS.CertManagerIssuerRef.Kind = "Issuer"
	cert, err := BuildCertManagerCertificate(p)
	require.NoError(t, err)

	spec, found, err := unstructured.NestedMap(cert.Object, "spec")
	require.NoError(t, err)
	require.True(t, found)

	assert.Equal(t, mmv2alpha1.TLSSecretName("github"), spec["secretName"])
	assert.NotContains(t, spec, "commonName", "X.509 CN must remain empty")
	assert.Equal(t, []interface{}{mmv2alpha1.PluginSAN("github", "mattermost")}, spec["dnsNames"])
	assert.Equal(t, "2160h", spec["duration"])
	assert.Equal(t, "720h", spec["renewBefore"])
}
