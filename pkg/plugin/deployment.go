// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"cmp"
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

// BuildDeployment builds the plugin Deployment with the default loader and runner images.
func BuildDeployment(p *mmv2alpha1.MattermostPlugin, tlsSecretName, dbSecretName string) *appsv1.Deployment {
	return BuildDeploymentWithImages(p, tlsSecretName, dbSecretName, "", "")
}

// BuildDeploymentWithImages builds a Restricted-PodSecurity Deployment. Images set on the
// CR win over the given defaults, and empty defaults fall back to the built-in images.
func BuildDeploymentWithImages(p *mmv2alpha1.MattermostPlugin, tlsSecretName, dbSecretName, defaultLoaderImage, defaultRunnerImage string) *appsv1.Deployment {
	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	labels := ResourceLabels(p)
	selector := SelectorLabels(p)

	replicas := p.EffectiveReplicas()
	maxUnavailable := intstr.FromInt32(0)
	maxSurge := intstr.FromInt32(1)
	automount := false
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
		{Name: EnvPluginVersion, Value: p.Spec.Version},
		{Name: EnvPermissionsSHA256, Value: p.Spec.PermissionsSHA256},
		{Name: EnvPluginRuntime, Value: string(p.EffectiveRuntime())},
		{Name: EnvPluginListenAddr, Value: fmt.Sprintf(":%d", PortMTLS)},
		{Name: EnvPluginProbeAddr, Value: fmt.Sprintf(":%d", PortMetrics)},
		{Name: EnvPluginGatewayURL, Value: gatewayURL},
		{Name: EnvCoreGatewaySAN, Value: gatewayHost},
		{Name: EnvPluginTLSDir, Value: MountPathTLS},
		{Name: EnvPluginPoolDivisor, Value: strconv.FormatInt(int64(p.EffectiveMaxReplicas()), 10)},
	}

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
		emptyDirVolume("tmp", "", "128Mi"),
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

	var initContainers []corev1.Container
	containerImage := p.Spec.Image
	isRunner := p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeRunner

	// The runner unpacks API.GetBundlePath() here when there is no loader-provided bundle.
	if isRunner && p.Spec.Bundle == nil {
		volumes = append(volumes, emptyDirVolume("bundle", "", "256Mi"))
		mounts = append(mounts, corev1.VolumeMount{
			Name:      "bundle",
			MountPath: MountPathBundle,
		})
		env = append(env, corev1.EnvVar{Name: EnvPluginBundleDir, Value: MountPathBundle})
		containerImage = cmp.Or(containerImage, defaultRunnerImage, mmv2alpha1.DefaultRunnerImage)
	}

	if bundle := p.Spec.Bundle; bundle != nil {
		loaderImage := cmp.Or(bundle.LoaderImage, defaultLoaderImage, mmv2alpha1.DefaultLoaderImage)
		if isRunner {
			containerImage = cmp.Or(containerImage, bundle.RunnerImage, defaultRunnerImage, mmv2alpha1.DefaultRunnerImage)
		} else {
			containerImage = cmp.Or(containerImage, loaderImage)
		}

		volumes = append(volumes, emptyDirVolume(PluginBundleVolumeName, "", "256Mi"))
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
				{Name: EnvLoaderBundleURL, Value: bundle.BundleURL},
				{Name: EnvLoaderBundleSHA256, Value: bundle.BundleSHA256},
				{Name: EnvLoaderBundleDir, Value: MountPathPluginBundle},
				{Name: EnvLoaderTLSCert, Value: MountPathTLS + "/tls.crt"},
				{Name: EnvLoaderTLSKey, Value: MountPathTLS + "/tls.key"},
				{Name: EnvLoaderTLSCA, Value: MountPathTLS + "/ca.crt"},
			},
			VolumeMounts: []corev1.VolumeMount{
				{Name: "tls", MountPath: MountPathTLS, ReadOnly: true},
				{Name: PluginBundleVolumeName, MountPath: MountPathPluginBundle},
				{Name: "tmp", MountPath: MountPathTmp},
			},
			SecurityContext: restrictedSecurityContext(),
		})
	}

	// Plugins that do not require a database must never receive DB credentials.
	var sidecars []corev1.Container
	helper := p.Spec.Database.CredentialHelper
	useHelper := helper != nil && helper.Image != ""
	if p.RequiresDatabase() && (dbSecretName != "" || useHelper) {
		poolerMode := cmp.Or(p.Spec.Database.PoolerMode, mmv2alpha1.PluginPoolerModeDirect)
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

		if useHelper {
			// The sidecar writes the DSN to memory only; the plugin mounts it read-only.
			volumes = append(volumes, emptyDirVolume("db-dsn", corev1.StorageMediumMemory, "16Mi"))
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
					{Name: "db-dsn", MountPath: MountPathDB},
				},
				SecurityContext: restrictedSecurityContext(),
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

	projections := make([]corev1.VolumeProjection, 0, len(p.Spec.SecretRefs))
	for _, ref := range p.Spec.SecretRefs {
		if ref.Name == "" {
			continue
		}
		projections = append(projections, corev1.VolumeProjection{
			Secret: &corev1.SecretProjection{LocalObjectReference: ref},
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

	// Proxy settings are deployment-time only, never part of the signed plugin.json.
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

	// User env vars must not override the runtime contract.
	reserved := map[string]struct{}{
		EnvPluginMode:                {},
		EnvPluginID:                  {},
		EnvPluginVersion:             {},
		EnvPermissionsSHA256:         {},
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
		EnvPluginDBIsolation:         {},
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
		// Plaintext probes so the kubelet never needs an mTLS client certificate.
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
		// Native sleep action because distroless images have no shell.
		Lifecycle: &corev1.Lifecycle{
			PreStop: &corev1.LifecycleHandler{
				Sleep: &corev1.SleepAction{Seconds: defaultPreStopSec},
			},
		},
		SecurityContext: restrictedSecurityContext(),
	}

	podSecurity := restrictedPodSecurityContext()
	podSecurity.FSGroup = podSecurity.RunAsGroup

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
					SecurityContext:               podSecurity,
					InitContainers:                initContainers,
					Containers:                    append([]corev1.Container{container}, sidecars...),
					Volumes:                       volumes,
				},
			},
		},
	}
}

// emptyDirVolume returns a size-limited emptyDir volume.
func emptyDirVolume(name string, medium corev1.StorageMedium, sizeLimit string) corev1.Volume {
	limit := resource.MustParse(sizeLimit)
	return corev1.Volume{
		Name: name,
		VolumeSource: corev1.VolumeSource{
			EmptyDir: &corev1.EmptyDirVolumeSource{Medium: medium, SizeLimit: &limit},
		},
	}
}

// restrictedSecurityContext satisfies the Restricted Pod Security Standard for a container.
func restrictedSecurityContext() *corev1.SecurityContext {
	runAsNonRoot, readOnlyRootFS, allowPrivEsc := true, true, false
	uid, gid := defaultNonRootUID, defaultNonRootGID
	return &corev1.SecurityContext{
		RunAsNonRoot:             &runAsNonRoot,
		RunAsUser:                &uid,
		RunAsGroup:               &gid,
		ReadOnlyRootFilesystem:   &readOnlyRootFS,
		AllowPrivilegeEscalation: &allowPrivEsc,
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
		SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}

func restrictedPodSecurityContext() *corev1.PodSecurityContext {
	runAsNonRoot := true
	uid, gid := defaultNonRootUID, defaultNonRootGID
	return &corev1.PodSecurityContext{
		RunAsNonRoot:   &runAsNonRoot,
		RunAsUser:      &uid,
		RunAsGroup:     &gid,
		SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
	}
}
