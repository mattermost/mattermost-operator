// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"fmt"
	"strconv"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	defaultNonRootUID int64 = 2000
	defaultNonRootGID int64 = 2000
	defaultPreStopSec int64 = 10
	defaultTermGrace  int64 = 60
	secretFileMode    int32 = 0400
)

// BuildServiceAccount returns a dedicated zero-RBAC ServiceAccount with token automount disabled.
func BuildServiceAccount(p *mmv2alpha1.MattermostPlugin) *corev1.ServiceAccount {
	automount := false
	return &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:      mmv2alpha1.ResourceName(p.Spec.PluginID),
			Namespace: p.Namespace,
			Labels:    ResourceLabels(p),
		},
		AutomountServiceAccountToken: &automount,
	}
}

// BuildDeployment constructs the Mode 2 (plugin-runner) or Mode 4 (v2 standalone) Deployment
// conforming to Plugin v2 §1, §4.2, and §4.3, using the default loader and runner images.
func BuildDeployment(p *mmv2alpha1.MattermostPlugin, tlsSecretName, dbSecretName string) *appsv1.Deployment {
	return BuildPluginDeployment(p, tlsSecretName, dbSecretName, mmv2alpha1.DefaultLoaderImage)
}

// BuildPluginDeployment constructs the Mode 2 (plugin-runner) or Mode 4 (v2 / v1-runner) Deployment
// conforming to Plugin v2 §1, §4.2, and §4.3 using the default runner image for v1-runner pods.
func BuildPluginDeployment(p *mmv2alpha1.MattermostPlugin, tlsSecretName, dbSecretName, defaultLoaderImage string) *appsv1.Deployment {
	return BuildPluginDeploymentWithImages(p, tlsSecretName, dbSecretName, defaultLoaderImage, mmv2alpha1.DefaultRunnerImage)
}

// BuildPluginDeploymentWithImages constructs the Mode 2 (plugin-runner) or Mode 4 (v2 / v1-runner)
// Deployment conforming to Plugin v2 §1, §4.2, and §4.3. When spec.bundle is set, it injects the
// plugin-v2-loader initContainer and /run/plugin-bundle emptyDir volume while preserving Restricted
// PodSecurity compliance. For runtime: v1-runner, it runs plugin-runner as the main container
// pointed at /run/plugin-bundle with MM_PLUGIN_V1_SUPERVISE=true.
func BuildPluginDeploymentWithImages(p *mmv2alpha1.MattermostPlugin, tlsSecretName, dbSecretName, defaultLoaderImage, defaultRunnerImage string) *appsv1.Deployment {
	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	labels := ResourceLabels(p)
	selector := SelectorLabels(p)

	replicas := p.EffectiveReplicas()
	maxUnavailable := intstr.FromInt32(0)
	maxSurge := intstr.FromInt32(1)
	automount := false
	runAsNonRoot := true
	readOnlyRootFS := true
	allowPrivEsc := false
	uid := defaultNonRootUID
	gid := defaultNonRootGID
	termGrace := defaultTermGrace
	mode0400 := secretFileMode

	gatewayPort := PortCoreGateway
	if p.Spec.NetworkPolicy.Egress != nil && p.Spec.NetworkPolicy.Egress.CoreGatewayPort > 0 {
		gatewayPort = p.Spec.NetworkPolicy.Egress.CoreGatewayPort
	}
	gatewayHost := mmv2alpha1.CoreGatewayHost(p.Namespace)
	gatewayURL := fmt.Sprintf("https://%s:%d", gatewayHost, gatewayPort)

	env := []corev1.EnvVar{
		{Name: EnvPluginMode, Value: PluginModeMTLS},
		{Name: EnvPluginID, Value: p.Spec.PluginID},
		{Name: EnvPluginRuntime, Value: string(p.EffectiveRuntime())},
		{Name: EnvPluginListenAddr, Value: fmt.Sprintf(":%d", PortMTLS)},
		{Name: EnvPluginProbeAddr, Value: fmt.Sprintf(":%d", PortMetrics)},
		{Name: EnvPluginGatewayURL, Value: gatewayURL},
		{Name: EnvCoreGatewaySAN, Value: gatewayHost},
		{Name: EnvPluginTLSDir, Value: MountPathTLS},
		{Name: EnvPluginPoolDivisor, Value: strconv.FormatInt(int64(p.EffectiveMaxReplicas()), 10)},
	}

	tmpSizeLimit := resource.MustParse("128Mi")
	volumes := []corev1.Volume{
		{
			// Directory mount (never subPath) so fsnotify detects K8s ..data symlink swaps.
			Name: "tls",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName:  tlsSecretName,
					DefaultMode: &mode0400,
				},
			},
		},
		{
			Name: "tmp",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{
					SizeLimit: &tmpSizeLimit,
				},
			},
		},
	}

	mounts := []corev1.VolumeMount{
		{
			Name:      "tls",
			MountPath: MountPathTLS,
			ReadOnly:  true,
		},
		{
			Name:      "tmp",
			MountPath: MountPathTmp,
		},
	}

	// System Console .tar.gz bundle source: attach plugin-v2-loader initContainer + /run/plugin-bundle emptyDir.
	var initContainers []corev1.Container
	containerImage := p.Spec.Image
	isRunner := p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeRunner

	// Mode 2 plugin-runner without spec.bundle needs a bounded writable emptyDir for API.GetBundlePath() unpack.
	if isRunner && p.Spec.Bundle == nil {
		bundleSizeLimit := resource.MustParse("256Mi")
		volumes = append(volumes, corev1.Volume{
			Name: "bundle",
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{
					SizeLimit: &bundleSizeLimit,
				},
			},
		})
		mounts = append(mounts, corev1.VolumeMount{
			Name:      "bundle",
			MountPath: MountPathBundle,
		})
		env = append(env, corev1.EnvVar{Name: EnvPluginBundleDir, Value: MountPathBundle})
		if containerImage == "" {
			if defaultRunnerImage != "" {
				containerImage = defaultRunnerImage
			} else {
				containerImage = mmv2alpha1.DefaultRunnerImage
			}
		}
	}

	if p.Spec.Bundle != nil {
		loaderImage := p.Spec.Bundle.LoaderImage
		if loaderImage == "" {
			loaderImage = defaultLoaderImage
		}
		if loaderImage == "" {
			loaderImage = mmv2alpha1.DefaultLoaderImage
		}
		if containerImage == "" {
			if isRunner {
				runnerImage := p.Spec.Bundle.RunnerImage
				if runnerImage == "" {
					runnerImage = defaultRunnerImage
				}
				if runnerImage == "" {
					runnerImage = mmv2alpha1.DefaultRunnerImage
				}
				containerImage = runnerImage
			} else {
				containerImage = loaderImage
			}
		}

		pluginBundleSizeLimit := resource.MustParse("256Mi")
		volumes = append(volumes, corev1.Volume{
			Name: PluginBundleVolumeName,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{
					SizeLimit: &pluginBundleSizeLimit,
				},
			},
		})
		mounts = append(mounts, corev1.VolumeMount{
			Name:      PluginBundleVolumeName,
			MountPath: MountPathPluginBundle,
			ReadOnly:  true,
		})
		env = append(env, corev1.EnvVar{Name: EnvPluginBundleDir, Value: MountPathPluginBundle})
		if isRunner {
			env = append(env,
				corev1.EnvVar{Name: EnvLoaderBundleDir, Value: MountPathPluginBundle},
				corev1.EnvVar{Name: EnvPluginV1Supervise, Value: "true"},
			)
		}

		initContainers = append(initContainers, corev1.Container{
			Name:            LoaderInitContainerName,
			Image:           loaderImage,
			ImagePullPolicy: p.Spec.ImagePullPolicy,
			Env: []corev1.EnvVar{
				{Name: EnvLoaderBundleURL, Value: p.Spec.Bundle.BundleURL},
				{Name: EnvLoaderBundleSHA256, Value: p.Spec.Bundle.BundleSHA256},
				{Name: EnvLoaderBundleDir, Value: MountPathPluginBundle},
				{Name: EnvLoaderTLSCert, Value: MountPathTLS + "/tls.crt"},
				{Name: EnvLoaderTLSKey, Value: MountPathTLS + "/tls.key"},
				{Name: EnvLoaderTLSCA, Value: MountPathTLS + "/ca.crt"},
			},
			VolumeMounts: []corev1.VolumeMount{
				{Name: "tls", MountPath: MountPathTLS, ReadOnly: true},
				{Name: PluginBundleVolumeName, MountPath: MountPathPluginBundle, ReadOnly: false},
				{Name: "tmp", MountPath: MountPathTmp},
			},
			SecurityContext: &corev1.SecurityContext{
				RunAsNonRoot:             &runAsNonRoot,
				RunAsUser:                &uid,
				RunAsGroup:               &gid,
				ReadOnlyRootFilesystem:   &readOnlyRootFS,
				AllowPrivilegeEscalation: &allowPrivEsc,
				Capabilities: &corev1.Capabilities{
					Drop: []corev1.Capability{"ALL"},
				},
				SeccompProfile: &corev1.SeccompProfile{
					Type: corev1.SeccompProfileTypeRuntimeDefault,
				},
			},
		})
	}

	// Only attach DB DSN env var and mount when the plugin actually requires database access.
	// Mode 2 pilots and Tier 0 (none) plugins receive zero DB credentials.
	var sidecars []corev1.Container
	if p.RequiresDatabase() && (dbSecretName != "" || (p.Spec.Database.CredentialHelper != nil && p.Spec.Database.CredentialHelper.Image != "")) {
		poolerMode := p.Spec.Database.PoolerMode
		if poolerMode == "" {
			poolerMode = mmv2alpha1.PluginPoolerModeDirect
		}
		env = append(env,
			corev1.EnvVar{Name: EnvPluginDBDSNFile, Value: PrimaryDSNFile},
			corev1.EnvVar{Name: EnvPluginDBPoolerMode, Value: string(poolerMode)},
			corev1.EnvVar{Name: EnvPluginDBTier, Value: string(p.EffectiveDatabaseTier())},
		)
		if isRunner && p.Spec.Database.LegacySharedOptIn {
			env = append(env, corev1.EnvVar{Name: EnvPluginLegacySharedDBOptIn, Value: "true"})
		}
		if p.Spec.Database.ReplicaDsnEnabled {
			env = append(env, corev1.EnvVar{Name: EnvPluginDBReplicaDSNFile, Value: ReplicaDSNFile})
		}
		if p.Spec.Database.SessionDsnEnabled {
			env = append(env, corev1.EnvVar{Name: EnvPluginDBSessionDSNFile, Value: SessionDSNFile})
		}

		if helper := p.Spec.Database.CredentialHelper; helper != nil && helper.Image != "" {
			// In-memory emptyDir shared RW by credential-helper sidecar and RO by plugin container (§3.2).
			memLimit := resource.MustParse("16Mi")
			volumes = append(volumes, corev1.Volume{
				Name: "db-dsn",
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{
						Medium:    corev1.StorageMediumMemory,
						SizeLimit: &memLimit,
					},
				},
			})
			refreshSec := helper.RefreshIntervalSeconds
			if refreshSec <= 0 {
				refreshSec = 600
			}
			sidecars = append(sidecars, corev1.Container{
				Name:            "db-credential-helper",
				Image:           helper.Image,
				ImagePullPolicy: p.Spec.ImagePullPolicy,
				Env: []corev1.EnvVar{
					{Name: "MM_CRED_PROVIDER", Value: helper.Provider},
					{Name: "MM_CRED_DSN_OUTPUT_FILE", Value: PrimaryDSNFile},
					{Name: "MM_CRED_REFRESH_SECONDS", Value: strconv.FormatInt(int64(refreshSec), 10)},
				},
				VolumeMounts: []corev1.VolumeMount{
					{Name: "db-dsn", MountPath: MountPathDB, ReadOnly: false},
				},
				SecurityContext: &corev1.SecurityContext{
					RunAsNonRoot:             &runAsNonRoot,
					RunAsUser:                &uid,
					RunAsGroup:               &gid,
					ReadOnlyRootFilesystem:   &readOnlyRootFS,
					AllowPrivilegeEscalation: &allowPrivEsc,
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
					SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
				},
			})
		} else {
			volumes = append(volumes, corev1.Volume{
				Name: "db-dsn",
				VolumeSource: corev1.VolumeSource{
					Secret: &corev1.SecretVolumeSource{
						SecretName:  dbSecretName,
						DefaultMode: &mode0400,
					},
				},
			})
		}
		mounts = append(mounts, corev1.VolumeMount{
			Name:      "db-dsn",
			MountPath: MountPathDB,
			ReadOnly:  true,
		})
	}

	// Optional external SecretRefs mounted at /var/run/secrets/mattermost/plugin-secrets (0400).
	if len(p.Spec.SecretRefs) > 0 {
		projections := make([]corev1.VolumeProjection, 0, len(p.Spec.SecretRefs))
		for _, ref := range p.Spec.SecretRefs {
			if ref.Name == "" {
				continue
			}
			projections = append(projections, corev1.VolumeProjection{
				Secret: &corev1.SecretProjection{
					LocalObjectReference: ref,
				},
			})
		}
		if len(projections) > 0 {
			volumes = append(volumes, corev1.Volume{
				Name: "plugin-secrets",
				VolumeSource: corev1.VolumeSource{
					Projected: &corev1.ProjectedVolumeSource{
						DefaultMode: &mode0400,
						Sources:     projections,
					},
				},
			})
			mounts = append(mounts, corev1.VolumeMount{
				Name:      "plugin-secrets",
				MountPath: MountPathPluginSecrets,
				ReadOnly:  true,
			})
			env = append(env, corev1.EnvVar{Name: EnvPluginSecretsDir, Value: MountPathPluginSecrets})
		}
	}

	// Optional deployment-time cooperative proxy settings (never inside signed plugin.json).
	if p.Spec.Proxy != nil {
		if p.Spec.Proxy.HTTPProxy != "" {
			env = append(env, corev1.EnvVar{Name: "HTTP_PROXY", Value: p.Spec.Proxy.HTTPProxy})
		}
		if p.Spec.Proxy.HTTPSProxy != "" {
			env = append(env, corev1.EnvVar{Name: "HTTPS_PROXY", Value: p.Spec.Proxy.HTTPSProxy})
		}
		if p.Spec.Proxy.NoProxy != "" {
			env = append(env, corev1.EnvVar{Name: "NO_PROXY", Value: p.Spec.Proxy.NoProxy})
		}
	}

	// Append user-specified extra env vars, filtering out reserved MM_PLUGIN_* / MM_CORE_* keys.
	reserved := map[string]struct{}{
		EnvPluginMode:                {},
		EnvPluginID:                  {},
		EnvPluginRuntime:             {},
		EnvPluginListenAddr:          {},
		EnvPluginProbeAddr:           {},
		EnvPluginGatewayURL:          {},
		EnvCoreGatewaySAN:            {},
		EnvPluginTLSDir:              {},
		EnvPluginDBDSNFile:           {},
		EnvPluginDBReplicaDSNFile:    {},
		EnvPluginDBSessionDSNFile:    {},
		EnvPluginDBTier:              {},
		EnvPluginLegacySharedDBOptIn: {},
		EnvPluginSecretsDir:          {},
		EnvPluginPoolDivisor:         {},
		EnvPluginDBPoolerMode:        {},
		EnvPluginBundleDir:           {},
	}
	for _, e := range p.Spec.Env {
		if _, isReserved := reserved[e.Name]; !isReserved {
			env = append(env, e)
		}
	}

	container := corev1.Container{
		Name:            "plugin",
		Image:           containerImage,
		ImagePullPolicy: p.Spec.ImagePullPolicy,
		Ports: []corev1.ContainerPort{
			{Name: "mtls", ContainerPort: PortMTLS, Protocol: corev1.ProtocolTCP},
			{Name: "metrics", ContainerPort: PortMetrics, Protocol: corev1.ProtocolTCP},
		},
		Env:          env,
		Resources:    p.Spec.Resources,
		VolumeMounts: mounts,
		// Plaintext probes on :9090 so Kubelet never needs mTLS client certs.
		LivenessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path:   "/livez",
					Port:   intstr.FromInt32(PortMetrics),
					Scheme: corev1.URISchemeHTTP,
				},
			},
			InitialDelaySeconds: 5,
			PeriodSeconds:       10,
			TimeoutSeconds:      2,
			FailureThreshold:    3,
		},
		ReadinessProbe: &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path:   "/readyz",
					Port:   intstr.FromInt32(PortMetrics),
					Scheme: corev1.URISchemeHTTP,
				},
			},
			InitialDelaySeconds: 2,
			PeriodSeconds:       5,
			TimeoutSeconds:      2,
			FailureThreshold:    3,
		},
		// Native K8s sleep preStop requires no shell in distroless/scratch images.
		Lifecycle: &corev1.Lifecycle{
			PreStop: &corev1.LifecycleHandler{
				Sleep: &corev1.SleepAction{Seconds: defaultPreStopSec},
			},
		},
		SecurityContext: &corev1.SecurityContext{
			RunAsNonRoot:             &runAsNonRoot,
			RunAsUser:                &uid,
			RunAsGroup:               &gid,
			ReadOnlyRootFilesystem:   &readOnlyRootFS,
			AllowPrivilegeEscalation: &allowPrivEsc,
			Capabilities: &corev1.Capabilities{
				Drop: []corev1.Capability{"ALL"},
			},
			SeccompProfile: &corev1.SeccompProfile{
				Type: corev1.SeccompProfileTypeRuntimeDefault,
			},
		},
	}

	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resName,
			Namespace: p.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: selector,
			},
			Strategy: appsv1.DeploymentStrategy{
				Type: appsv1.RollingUpdateDeploymentStrategyType,
				RollingUpdate: &appsv1.RollingUpdateDeployment{
					MaxUnavailable: &maxUnavailable,
					MaxSurge:       &maxSurge,
				},
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels,
				},
				Spec: corev1.PodSpec{
					ServiceAccountName:            resName,
					AutomountServiceAccountToken:  &automount,
					TerminationGracePeriodSeconds: &termGrace,
					ImagePullSecrets:              p.Spec.ImagePullSecrets,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &runAsNonRoot,
						RunAsUser:    &uid,
						RunAsGroup:   &gid,
						FSGroup:      &gid,
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					InitContainers: initContainers,
					Containers:     append([]corev1.Container{container}, sidecars...),
					Volumes:        volumes,
				},
			},
		},
	}
}
