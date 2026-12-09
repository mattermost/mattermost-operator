package mattermost

import (
	"fmt"
	"testing"

	networkingv1 "k8s.io/api/networking/v1"

	mattermostv1alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v1alpha1"
	"github.com/mattermost/mattermost-operator/pkg/database"
	"github.com/mattermost/mattermost-operator/pkg/utils"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TODO: improve these tests beyond basic checks
// Going forward, when new logic is added for constructing a kubernetes resource
// to run Mattermost, the test for that resource should be updated to check that
// the right configuration is present.

func TestGenerateService(t *testing.T) {
	tests := []struct {
		name string
		spec mattermostv1alpha1.ClusterInstallationSpec
	}{
		{
			name: "type headless",
			spec: mattermostv1alpha1.ClusterInstallationSpec{},
		},
		{
			name: "type load-balancer",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				UseServiceLoadBalancer: true,
			},
		},
	}

	expectPort := func(t *testing.T, service *corev1.Service, portNumber int32) {
		t.Helper()
		for _, port := range service.Spec.Ports {
			if port.Port == portNumber {
				return
			}
		}
		assert.Fail(t, fmt.Sprintf("failed to find port %d on service", portNumber))
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mattermost := &mattermostv1alpha1.ClusterInstallation{
				Spec: tt.spec,
			}

			service := GenerateService(mattermost, "", "")
			require.NotNil(t, service)

			if mattermost.Spec.UseServiceLoadBalancer {
				assert.Equal(t, service.Spec.Type, corev1.ServiceTypeLoadBalancer)
				expectPort(t, service, 80)
				expectPort(t, service, 443)
			} else {
				expectPort(t, service, 8065)
				expectPort(t, service, 8067)
			}

			assert.True(t, service.Spec.PublishNotReadyAddresses)
		})
	}
}

func TestGenerateIngress(t *testing.T) {
	tests := []struct {
		name string
		spec mattermostv1alpha1.ClusterInstallationSpec
	}{
		{
			name: "no tls",
			spec: mattermostv1alpha1.ClusterInstallationSpec{},
		},
		{
			name: "use tls",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				UseIngressTLS: true,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mattermost := &mattermostv1alpha1.ClusterInstallation{
				Spec: tt.spec,
			}

			ingress := GenerateIngress(mattermost, "", "", nil)
			require.NotNil(t, ingress)

			assert.Equal(t, networkingv1.PathTypeImplementationSpecific, *ingress.Spec.Rules[0].HTTP.Paths[0].PathType)

			if mattermost.Spec.UseIngressTLS {
				assert.NotNil(t, ingress.Spec.TLS)
			} else {
				assert.Nil(t, ingress.Spec.TLS)
			}
		})
	}
}

func TestGenerateDeployment(t *testing.T) {
	tests := []struct {
		name     string
		spec     mattermostv1alpha1.ClusterInstallationSpec
		database *database.Info
		want     *appsv1.Deployment
	}{
		{
			name: "has license",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				MattermostLicenseSecret: "license-secret",
			},
			want: &appsv1.Deployment{},
		},
		{
			name: "external database",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				Database: mattermostv1alpha1.Database{
					Secret: "database-secret",
				},
			},
			database: &database.Info{External: true},
			want:     &appsv1.Deployment{},
		},
		{
			name: "external database with reader endpoints",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				Database: mattermostv1alpha1.Database{
					Secret: "database-secret",
				},
			},
			database: &database.Info{External: true, ReaderEndpoints: true},
			want:     &appsv1.Deployment{},
		},
		{
			name: "external known database with check url",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				Database: mattermostv1alpha1.Database{
					Secret: "database-secret",
				},
			},
			database: &database.Info{External: true, DatabaseCheckURL: true, ExternalDBType: database.PostgreSQLDatabase},
			want:     &appsv1.Deployment{},
		},
		{
			name: "external unknown database with check url",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				Database: mattermostv1alpha1.Database{
					Secret: "database-secret",
				},
			},
			database: &database.Info{External: true, DatabaseCheckURL: true, ExternalDBType: "cockroach"},
			want:     &appsv1.Deployment{},
		},
		{
			name: "node selector 1",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				NodeSelector: map[string]string{"type": "compute"},
			},
			want: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							NodeSelector: map[string]string{"type": "compute"},
						},
					},
				},
			},
		},
		{
			name: "node selector 2",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				NodeSelector: map[string]string{"type": "compute", "size": "big", "region": "iceland"},
			},
			want: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							NodeSelector: map[string]string{"type": "compute", "size": "big", "region": "iceland"},
						},
					},
				},
			},
		},
		{
			name: "node selector nil",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				NodeSelector: nil,
			},
			want: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							NodeSelector: nil,
						},
					},
				},
			},
		},
		{
			name: "affinity 1",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				Affinity: &corev1.Affinity{
					PodAffinity: &corev1.PodAffinity{
						RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{
							{
								LabelSelector: &metav1.LabelSelector{
									MatchLabels: map[string]string{"key": "value"},
								},
							},
						},
					},
				},
			},
			want: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Affinity: &corev1.Affinity{
								PodAffinity: &corev1.PodAffinity{
									RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{
										{
											LabelSelector: &metav1.LabelSelector{
												MatchLabels: map[string]string{"key": "value"},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
		{
			name: "affinity nil",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				Affinity: nil,
			},
			want: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Affinity: nil,
						},
					},
				},
			},
		},
		{
			name: "negative app replica",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				Replicas: -1,
			},
			want: &appsv1.Deployment{
				Spec: appsv1.DeploymentSpec{
					Replicas: utils.NewInt32(0),
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mattermost := &mattermostv1alpha1.ClusterInstallation{
				Spec: tt.spec,
			}
			databaseInfo := tt.database
			if databaseInfo == nil {
				databaseInfo = &database.Info{}
			}

			deployment := GenerateDeployment(mattermost, databaseInfo, "", "", "service-account", "", "")
			require.NotNil(t, deployment)

			assert.Equal(t, "service-account", deployment.Spec.Template.Spec.ServiceAccountName)
			assert.Equal(t, tt.want.Spec.Template.Spec.NodeSelector, deployment.Spec.Template.Spec.NodeSelector)
			assert.Equal(t, tt.want.Spec.Template.Spec.Affinity, deployment.Spec.Template.Spec.Affinity)

			mattermostAppContainer := mattermost.GetMattermostAppContainerFromDeployment(deployment)
			require.NotNil(t, mattermostAppContainer)

			// Basic env var check to ensure the key exists.
			assertEnvVarExists(t, "MM_CONFIG", mattermostAppContainer.Env)
			assertEnvVarExists(t, "MM_METRICSSETTINGS_LISTENADDRESS", mattermostAppContainer.Env)
			assertEnvVarExists(t, "MM_METRICSSETTINGS_ENABLE", mattermostAppContainer.Env)
			assertEnvVarExists(t, "MM_PLUGINSETTINGS_ENABLEUPLOADS", mattermostAppContainer.Env)
			assertEnvVarExists(t, "MM_FILESETTINGS_MAXFILESIZE", mattermostAppContainer.Env)
			assertEnvVarExists(t, "MM_INSTALL_TYPE", mattermostAppContainer.Env)

			// Passed ingress name is empty -- SiteURL should not be set.
			assertEnvVarNotExist(t, "MM_SERVICESETTINGS_SITEURL", mattermostAppContainer.Env)

			if databaseInfo.HasReaderEndpoints() {
				assertEnvVarExists(t, "MM_SQLSETTINGS_DATASOURCEREPLICAS", mattermostAppContainer.Env)
			}

			if !databaseInfo.IsExternal() {
				assertEnvVarExists(t, "MYSQL_USERNAME", mattermostAppContainer.Env)
				assertEnvVarExists(t, "MYSQL_PASSWORD", mattermostAppContainer.Env)
			}

			// Init container check.
			expectedInitContainers := 0 // Due to disabling DB setup job we start with 0 init containers
			if !databaseInfo.IsExternal() {
				expectedInitContainers++
			} else if databaseInfo.IsExternal() && databaseInfo.HasDatabaseCheckURL() {
				if databaseInfo.ExternalDBType == database.MySQLDatabase ||
					databaseInfo.ExternalDBType == database.PostgreSQLDatabase {
					expectedInitContainers++
				}
			}
			if !mattermost.Spec.Minio.IsExternal() {
				expectedInitContainers += 2
			}
			assert.Equal(t, expectedInitContainers, len(deployment.Spec.Template.Spec.InitContainers))

			// Container check.
			assert.Equal(t, 1, len(deployment.Spec.Template.Spec.Containers))
		})
	}

	t.Run("should set SiteURL env if ingress name provided", func(t *testing.T) {
		mattermost := &mattermostv1alpha1.ClusterInstallation{
			Spec: mattermostv1alpha1.ClusterInstallationSpec{},
		}
		dbInfo := &database.Info{}

		deployment := GenerateDeployment(mattermost, dbInfo, "", "my-mattermost.com", "", "", "")
		mattermostAppContainer := mattermost.GetMattermostAppContainerFromDeployment(deployment)

		assertEnvVarEqual(t, "MM_SERVICESETTINGS_SITEURL", "https://my-mattermost.com", mattermostAppContainer.Env)
	})
}

func TestGenerateDeployment_ClusterSettings(t *testing.T) {
	for _, tt := range []struct {
		name      string
		spec      mattermostv1alpha1.ClusterInstallationSpec
		clustered bool
	}{
		{name: "no replicas", spec: mattermostv1alpha1.ClusterInstallationSpec{Replicas: 0}},
		{name: "single replica", spec: mattermostv1alpha1.ClusterInstallationSpec{Replicas: 1}},
		{name: "two replicas", spec: mattermostv1alpha1.ClusterInstallationSpec{Replicas: 2}, clustered: true},
		{
			name: "single replica with canary",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				Replicas: 1,
				Canary:   mattermostv1alpha1.Canary{Enable: true},
			},
			clustered: true,
		},
		{
			name: "single replica with blue/green",
			spec: mattermostv1alpha1.ClusterInstallationSpec{
				Replicas:  1,
				BlueGreen: mattermostv1alpha1.BlueGreen{Enable: true},
			},
			clustered: true,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mattermost := &mattermostv1alpha1.ClusterInstallation{Spec: tt.spec}

			deployment := GenerateDeployment(mattermost, &database.Info{}, "", "", "service-account", "", "")
			env := mattermost.GetMattermostAppContainerFromDeployment(deployment).Env

			if tt.clustered {
				assertEnvVarExists(t, "MM_CLUSTERSETTINGS_ENABLE", env)
				assertEnvVarExists(t, "MM_CLUSTERSETTINGS_CLUSTERNAME", env)
			} else {
				assertEnvVarNotExist(t, "MM_CLUSTERSETTINGS_ENABLE", env)
				assertEnvVarNotExist(t, "MM_CLUSTERSETTINGS_CLUSTERNAME", env)
			}
		})
	}
}

func TestGenerateRBACResources(t *testing.T) {
	roleName := "role"
	saName := "service-account"
	mattermost := &mattermostv1alpha1.ClusterInstallation{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "test-mm",
			Namespace: "test-namespace",
		},
	}

	serviceAccount := GenerateServiceAccount(mattermost, saName)
	require.Equal(t, saName, serviceAccount.Name)
	require.Equal(t, mattermost.Namespace, serviceAccount.Namespace)
	require.Equal(t, 1, len(serviceAccount.OwnerReferences))

	role := GenerateRole(mattermost, roleName)
	require.Equal(t, roleName, role.Name)
	require.Equal(t, mattermost.Namespace, role.Namespace)
	require.Equal(t, 1, len(role.OwnerReferences))
	require.Equal(t, 1, len(role.Rules))

	roleBinding := GenerateRoleBinding(mattermost, roleName, saName)
	require.Equal(t, roleName, roleBinding.Name)
	require.Equal(t, mattermost.Namespace, roleBinding.Namespace)
	require.Equal(t, 1, len(roleBinding.OwnerReferences))
	require.Equal(t, 1, len(roleBinding.Subjects))
	require.Equal(t, saName, roleBinding.Subjects[0].Name)
	require.Equal(t, roleName, roleBinding.RoleRef.Name)
}

func assertEnvVarExists(t *testing.T, name string, env []corev1.EnvVar) {
	for _, e := range env {
		if e.Name == name {
			return
		}
	}

	assert.Fail(t, fmt.Sprintf("failed to find env var %s", name))
}

func assertEnvVarNotExist(t *testing.T, name string, env []corev1.EnvVar) {
	for _, e := range env {
		if e.Name == name {
			assert.Fail(t, fmt.Sprintf("found env var that should not exist: %s", name))
		}
	}
}
