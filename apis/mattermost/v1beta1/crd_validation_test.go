package v1beta1

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"sigs.k8s.io/yaml"
)

func crdPropertySchema(t *testing.T, crdPath, version string, path ...string) apiextensionsv1.JSONSchemaProps {
	t.Helper()

	raw, err := os.ReadFile(crdPath)
	require.NoError(t, err)

	crd := &apiextensionsv1.CustomResourceDefinition{}
	require.NoError(t, yaml.Unmarshal(raw, crd))

	var props *apiextensionsv1.JSONSchemaProps
	for _, v := range crd.Spec.Versions {
		if v.Name == version {
			props = v.Schema.OpenAPIV3Schema
		}
	}
	require.NotNil(t, props, "version %s not found in %s", version, crdPath)

	for _, p := range path {
		child, ok := props.Properties[p]
		require.True(t, ok, "property %s not found", p)
		props = &child
	}
	return *props
}

// The API server evaluates this rule; the test guards against it being dropped
// from the generated CRD. SetDefaults covers resources stored without it.
func TestCRDPodDisruptionBudgetValidation(t *testing.T) {
	s := crdPropertySchema(t, "../../../config/crd/bases/installation.mattermost.com_mattermosts.yaml",
		"v1beta1", "spec", "podDisruptionBudget")

	require.Len(t, s.XValidations, 1)
	assert.Equal(t, "!(has(self.minAvailable) && has(self.maxUnavailable))", s.XValidations[0].Rule)
	assert.Equal(t, "minAvailable and maxUnavailable are mutually exclusive", s.XValidations[0].Message)
}
