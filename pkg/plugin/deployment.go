// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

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

	loaderMaxPackedBytes   = 256 << 20 // Core serves nothing larger.
	loaderMaxUnpackedBytes = 1 << 30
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
func BuildDeployment(p *mmv2alpha1.MattermostPlugin, tlsSecretName string, db *DatabaseSecret) *appsv1.Deployment {
	return BuildDeploymentWithImages(p, tlsSecretName, db, nil, "", "")
}

// BuildDeploymentWithImages builds a Restricted-PodSecurity Deployment. Images set on the
// CR win over the given defaults, and empty defaults fall back to the built-in images. db is nil
// for a plugin without database access. coreEnv is Mattermost's own spec.mattermostEnv, which a v1
// plugin inherits.
func BuildDeploymentWithImages(p *mmv2alpha1.MattermostPlugin, tlsSecretName string, db *DatabaseSecret, coreEnv []corev1.EnvVar, defaultLoaderImage, defaultRunnerImage string) *appsv1.Deployment {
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

	// A pod that exceeds a volume's size limit is evicted, and v1 plugins have no limit today.
	isRunner := p.IsRunner()
	// The bundle's volume holds the archive and the extracted files at the same time.
	tmpLimit, bundleLimit := "128Mi", strconv.Itoa(loaderMaxPackedBytes+loaderMaxUnpackedBytes)
	if isRunner {
		tmpLimit, bundleLimit = "", ""
	}

	env := []corev1.EnvVar{
		{Name: EnvPluginMode, Value: PluginModeMTLS},
		{Name: EnvPluginID, Value: p.Spec.PluginID},
		{Name: EnvPluginVersion, Value: p.Spec.Version},
		{Name: EnvPermissionsSHA256, Value: p.Spec.PermissionsSHA256},
		{Name: EnvPluginRuntime, Value: string(p.EffectiveRuntime())},
		{Name: EnvPluginListenAddr, Value: fmt.Sprintf(":%d", HooksPort(p))},
		{Name: EnvPluginProbeAddr, Value: fmt.Sprintf(":%d", PortMetrics)},
		{Name: EnvPluginGatewayURL, Value: gatewayURL},
		{Name: EnvCoreGatewaySAN, Value: gatewayHost},
		{Name: EnvPluginTLSDir, Value: MountPathTLS},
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
		emptyDirVolume("tmp", tmpLimit),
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

	var podAnnotations map[string]string
	var initContainers []corev1.Container
	var containerCommand []string
	containerImage := p.Spec.Image

	if isRunner {
		env = append(env, corev1.EnvVar{Name: EnvPluginWorkDir, Value: MountPathRunnerWorkDir})
		volumes = append(volumes, emptyDirVolume("workdir", ""))
		mounts = append(mounts, corev1.VolumeMount{Name: "workdir", MountPath: MountPathRunnerWorkDir})
	}

	// The runner unpacks API.GetBundlePath() here when there is no loader-provided bundle.
	if isRunner && p.Spec.Bundle == nil {
		volumes = append(volumes, emptyDirVolume("bundle", bundleLimit))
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
		} else if containerImage == "" {
			containerImage = loaderImage
			containerCommand = []string{PathPluginExecutable}
		}

		volumes = append(volumes, emptyDirVolume(PluginBundleVolumeName, bundleLimit))
		mounts = append(mounts, corev1.VolumeMount{
			Name:      PluginBundleVolumeName,
			MountPath: MountPathPluginBundle,
			ReadOnly:  true,
		})
		// The runner finds the plugin's directory itself. A native plugin expects its files right here.
		pluginDir := PathPluginRoot
		if isRunner {
			pluginDir = MountPathPluginBundle
		}
		env = append(env, corev1.EnvVar{Name: EnvPluginBundleDir, Value: pluginDir})
		if isRunner {
			env = append(env,
				corev1.EnvVar{Name: EnvLoaderBundleDir, Value: MountPathPluginBundle},
				corev1.EnvVar{Name: EnvPluginV1Supervise, Value: "true"},
			)
			// Some v1 plugins open their files as ./plugins/<id>/.
			mounts = append(mounts, corev1.VolumeMount{
				Name:      PluginBundleVolumeName,
				MountPath: MountPathRunnerWorkDir + "/plugins",
				ReadOnly:  true,
			})
		}

		loaderEnv := []corev1.EnvVar{
			{Name: EnvLoaderBundleURL, Value: bundle.BundleURL},
			{Name: EnvLoaderBundleSHA256, Value: bundle.BundleSHA256},
			{Name: EnvLoaderBundleDir, Value: MountPathPluginBundle},
			{Name: EnvLoaderTLSCert, Value: MountPathTLS + "/tls.crt"},
			{Name: EnvLoaderTLSKey, Value: MountPathTLS + "/tls.key"},
			{Name: EnvLoaderTLSCA, Value: MountPathTLS + "/ca.crt"},
			// Many plugins exceed the loader's own defaults of 128 and 256 MiB.
			{Name: EnvLoaderMaxPacked, Value: strconv.Itoa(loaderMaxPackedBytes)},
			{Name: EnvLoaderMaxUnpacked, Value: strconv.Itoa(loaderMaxUnpackedBytes)},
		}
		if !isRunner {
			loaderEnv = append(loaderEnv, corev1.EnvVar{Name: EnvLoaderRootLink, Value: PathPluginRoot})
		}
		if containerCommand != nil {
			loaderEnv = append(loaderEnv, corev1.EnvVar{Name: EnvLoaderExecutableLink, Value: PathPluginExecutable})
		}

		initContainers = append(initContainers, corev1.Container{
			Name:            LoaderInitContainerName,
			Image:           loaderImage,
			ImagePullPolicy: p.Spec.ImagePullPolicy,
			Env:             loaderEnv,
			VolumeMounts: []corev1.VolumeMount{
				{Name: "tls", MountPath: MountPathTLS, ReadOnly: true},
				{Name: PluginBundleVolumeName, MountPath: MountPathPluginBundle},
				{Name: "tmp", MountPath: MountPathTmp},
			},
			SecurityContext: restrictedSecurityContext(),
		})
	}

	if db != nil {
		volumes = append(volumes, db.volume())
		mounts = append(mounts, db.volumeMount())
		env = append(env, db.env()...)
		if limit := p.Spec.Database.ConnectionLimit; limit > 0 {
			env = append(env, corev1.EnvVar{Name: EnvPluginDBConnLimit, Value: strconv.Itoa(int(limit))})
		}
		podAnnotations = map[string]string{AnnotationDatabaseSecretVersion: db.Version}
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
		EnvPluginMode:        {},
		EnvPluginID:          {},
		EnvPluginVersion:     {},
		EnvPermissionsSHA256: {},
		EnvPluginRuntime:     {},
		EnvPluginListenAddr:  {},
		EnvPluginProbeAddr:   {},
		EnvPluginGatewayURL:  {},
		EnvCoreGatewaySAN:    {},
		EnvPluginTLSDir:      {},
		EnvPluginDBDSNFile:   {},
		EnvPluginDBAccess:    {},
		EnvPluginSecretsDir:  {},
		EnvPluginBundleDir:   {},
		EnvPluginWorkDir:     {},
	}
	if !isRunner {
		reserved[EnvPluginDBConnLimit] = struct{}{}
	}
	for _, e := range p.Spec.Env {
		if _, isReserved := reserved[e.Name]; !isReserved {
			env = append(env, e)
		}
	}
	if isRunner {
		env = append(inheritedEnv(coreEnv, env), env...)
	}

	container := corev1.Container{
		Name:            "plugin",
		Image:           containerImage,
		Command:         containerCommand,
		ImagePullPolicy: p.Spec.ImagePullPolicy,
		Ports: []corev1.ContainerPort{
			{Name: "mtls", ContainerPort: HooksPort(p), Protocol: corev1.ProtocolTCP},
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

	// A runner's pod may wait for its turn forever, for example Calls without rtcd. That is not a
	// failed rollout, and this value turns the deadline off.
	var progressDeadline *int32
	if isRunner {
		progressDeadline = new(int32(math.MaxInt32))
	}

	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resName,
			Namespace: p.Namespace,
			Labels:    labels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas:                &replicas,
			ProgressDeadlineSeconds: progressDeadline,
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
					Labels:      labels,
					Annotations: podAnnotations,
				},
				Spec: corev1.PodSpec{
					ServiceAccountName:            resName,
					AutomountServiceAccountToken:  &automount,
					TerminationGracePeriodSeconds: &termGrace,
					ImagePullSecrets:              p.Spec.ImagePullSecrets,
					SecurityContext:               podSecurity,
					InitContainers:                initContainers,
					Containers:                    []corev1.Container{container},
					Volumes:                       volumes,
				},
			},
		},
	}
}

// inheritedEnv returns the variables from coreEnv that own does not set. Secret references stay
// references. Database and cache settings are left out: they can contain passwords, and the runner
// doesn't pass them to the plugin.
func inheritedEnv(coreEnv, own []corev1.EnvVar) []corev1.EnvVar {
	var inherited []corev1.EnvVar
	for _, e := range coreEnv {
		isSet := slices.ContainsFunc(own, func(o corev1.EnvVar) bool { return o.Name == e.Name })
		if !isSet && e.Name != "MM_CONFIG" && !strings.HasPrefix(e.Name, "MM_SQLSETTINGS_") && !strings.HasPrefix(e.Name, "MM_CACHESETTINGS_") {
			inherited = append(inherited, e)
		}
	}
	return inherited
}

// emptyDirVolume returns an emptyDir volume. An empty sizeLimit means no limit.
func emptyDirVolume(name, sizeLimit string) corev1.Volume {
	source := &corev1.EmptyDirVolumeSource{}
	if sizeLimit != "" {
		limit := resource.MustParse(sizeLimit)
		source.SizeLimit = &limit
	}
	return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: source}}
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
