package mattermost

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/go-logr/logr"
	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
	pkgUtils "github.com/mattermost/mattermost-operator/pkg/utils"

	rbacv1 "k8s.io/api/rbac/v1"

	mattermostv1alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const (
	ingressClassAnnotation = "kubernetes.io/ingress.class"
	defaultCorePreStopSec  = int64(10)
)

// sanitizeIngressAnnotations filters out annotations that could allow arbitrary
// nginx/ingress controller config injection via snippet directives.
// Dropped keys are logged via logger when provided.
func sanitizeIngressAnnotations(annotations map[string]string, logger logr.Logger) map[string]string {
	if annotations == nil {
		return nil
	}
	safe := make(map[string]string, len(annotations))
	for k, v := range annotations {
		lower := strings.ToLower(k)
		if strings.Contains(lower, "snippet") {
			logger.Info("dropped unsafe ingress annotation", "key", k, "reason", "contains snippet")
			continue
		}
		if strings.ContainsAny(v, "\r\n") {
			logger.Info("dropped unsafe ingress annotation", "key", k, "reason", "value contains newline")
			continue
		}
		safe[k] = v
	}
	return safe
}

type DatabaseConfig interface {
	EnvVars(mattermost *mmv1beta.Mattermost) []corev1.EnvVar
	InitContainers(mattermost *mmv1beta.Mattermost) []corev1.Container
}

type FileStoreConfig interface {
	EnvVars(mattermost *mmv1beta.Mattermost) []corev1.EnvVar
	InitContainers(mattermost *mmv1beta.Mattermost) []corev1.Container
	Volumes(mattermost *mmv1beta.Mattermost) ([]corev1.Volume, []corev1.VolumeMount)
}

// GenerateServiceV1Beta returns the service for the Mattermost app.
func GenerateServiceV1Beta(mattermost *mmv1beta.Mattermost) *corev1.Service {
	annotations := mergeStringMaps(nil, mattermost.Spec.ServiceAnnotations)

	if mattermost.AWSLoadBalancerEnabled() {
		// Create a NodePort service because the ALB requires it
		service := newServiceV1Beta(mattermost, annotations)
		return configureMattermostServiceNodePort(service)
	}

	if mattermost.Spec.UseServiceLoadBalancer {
		// Create a LoadBalancer service with additional annotations provided in
		// the Mattermost Spec. The LoadBalancer is directly accessible from
		// outside the cluster thus exposes ports 80 and 443.
		service := newServiceV1Beta(mattermost, annotations)
		return configureMattermostLoadBalancerService(service)
	}

	// Create a headless service which is not directly accessible from outside
	// the cluster and thus exposes a custom port.
	service := newServiceV1Beta(mattermost, annotations)
	return configureMattermostService(service)
}

func configureMattermostLoadBalancerService(service *corev1.Service) *corev1.Service {
	service.Spec.Ports = []corev1.ServicePort{
		{
			Name:        "http",
			Port:        80,
			AppProtocol: pkgUtils.NewString("http"),
			TargetPort:  intstr.FromString("app"),
		},
		{
			Name:        "https",
			Port:        443,
			AppProtocol: pkgUtils.NewString("https"),
			TargetPort:  intstr.FromString("app"),
		},
	}
	service.Spec.Type = corev1.ServiceTypeLoadBalancer

	return service
}

func configureMattermostService(service *corev1.Service) *corev1.Service {
	service = configureMattermostServicePorts(service)
	service.Spec.ClusterIP = corev1.ClusterIPNone
	service.Spec.Type = corev1.ServiceTypeClusterIP

	return service
}

func configureMattermostServiceNodePort(service *corev1.Service) *corev1.Service {
	service = configureMattermostServicePorts(service)
	service.Spec.Type = corev1.ServiceTypeNodePort

	return service
}

func configureMattermostServicePorts(service *corev1.Service) *corev1.Service {
	service.Spec.Ports = []corev1.ServicePort{
		{
			Port:        8065,
			Name:        "app",
			AppProtocol: pkgUtils.NewString("http"),
			TargetPort:  intstr.FromString("app"),
		},
		{
			Port:        8067,
			Name:        "metrics",
			AppProtocol: pkgUtils.NewString("http"),
			TargetPort:  intstr.FromString("metrics"),
		},
	}

	return service
}

// GenerateIngressV1Beta returns the ingress for the Mattermost app.
func GenerateIngressV1Beta(mattermost *mmv1beta.Mattermost, logger logr.Logger) *networkingv1.Ingress {
	ingressAnnotations := map[string]string{
		"nginx.ingress.kubernetes.io/proxy-body-size": "1000M",
	}
	// This is somewhat tricky as you cannot set both ingress.class annotation
	// and spec.IngressClassName when creating Ingress.
	// At the same time older Nginx do not recognize spec.IngressClassName,
	// so we cannot transition to using only new field.
	// Both can exist if one is added on update therefore we leave the option of
	// specifying ingress.class annotation in IngressAnnotations.
	if mattermost.GetIngressClass() == nil {
		// TODO: for Operator v2 we should change the default behavior to do not to set this annotation.
		ingressAnnotations[ingressClassAnnotation] = "nginx"
	}

	for k, v := range sanitizeIngressAnnotations(mattermost.GetIngresAnnotations(), logger) {
		ingressAnnotations[k] = v
	}

	hosts := mattermost.GetIngressHostNames()

	ingress := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:            mattermost.Name,
			Namespace:       mattermost.Namespace,
			Labels:          mattermost.MattermostLabels(mattermost.Name),
			OwnerReferences: MattermostOwnerReference(mattermost),
			Annotations:     ingressAnnotations,
		},
		Spec: networkingv1.IngressSpec{
			IngressClassName: mattermost.GetIngressClass(),
			Rules:            makeIngressRules(hosts, mattermost),
		},
	}

	if mattermost.GetIngressTLSSecret() != "" {
		ingress.Spec.TLS = []networkingv1.IngressTLS{
			{
				// TODO: for now we use the same secret for all hosts.
				// We can easily extend this in the future by adding another filed to IngressHost.
				Hosts:      hosts,
				SecretName: mattermost.GetIngressTLSSecret(),
			},
		}
	}

	return ingress
}

func GenerateALBIngressClassV1Beta(mattermost *mmv1beta.Mattermost) *networkingv1.IngressClass {
	ingressClass := &networkingv1.IngressClass{
		ObjectMeta: metav1.ObjectMeta{
			Name:            mattermost.Name,
			Namespace:       mattermost.Namespace,
			Labels:          mattermost.MattermostLabels(mattermost.Name),
			OwnerReferences: MattermostOwnerReference(mattermost),
		},
		Spec: networkingv1.IngressClassSpec{
			Controller: "ingress.k8s.aws/alb",
		},
	}

	return ingressClass
}

// GenerateIngressALBIngressV1Beta returns the AWS ALB ingress for the Mattermost app.
func GenerateALBIngressV1Beta(mattermost *mmv1beta.Mattermost, logger logr.Logger) *networkingv1.Ingress {
	ingressAnnotations := map[string]string{}

	if mattermost.Spec.AWSLoadBalancerController.InternetFacing {
		ingressAnnotations["alb.ingress.kubernetes.io/scheme"] = "internet-facing"
	} else {
		ingressAnnotations["alb.ingress.kubernetes.io/scheme"] = "internal"
	}

	if mattermost.Spec.AWSLoadBalancerController.CertificateARN != "" {
		ingressAnnotations["alb.ingress.kubernetes.io/certificate-arn"] = mattermost.Spec.AWSLoadBalancerController.CertificateARN
		ingressAnnotations["alb.ingress.kubernetes.io/ssl-redirect"] = "443"
		ingressAnnotations["alb.ingress.kubernetes.io/listen-ports"] = `[{"HTTP": 80}, {"HTTPS":443}]`
	} else {
		ingressAnnotations["alb.ingress.kubernetes.io/listen-ports"] = `[{"HTTP": 8065}]`
	}

	for k, v := range sanitizeIngressAnnotations(mattermost.GetAWSLoadBalancerIngressAnnotations(), logger) {
		ingressAnnotations[k] = v
	}

	hosts := mattermost.GetAWSLoadBalancerHostNames()

	ingress := &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{
			Name:            mattermost.Name,
			Namespace:       mattermost.Namespace,
			Labels:          mattermost.MattermostLabels(mattermost.Name),
			OwnerReferences: MattermostOwnerReference(mattermost),
			Annotations:     ingressAnnotations,
		},
		Spec: networkingv1.IngressSpec{
			Rules: makeIngressRules(hosts, mattermost),
		},
	}

	if mattermost.Spec.AWSLoadBalancerController.IngressClassName != "" {
		ingress.Spec.IngressClassName = pkgUtils.NewString(mattermost.Spec.AWSLoadBalancerController.IngressClassName)
	} else {
		ingress.Spec.IngressClassName = pkgUtils.NewString(mattermost.Name)
	}

	return ingress
}

func makeIngressRules(hosts []string, mattermost *mmv1beta.Mattermost) []networkingv1.IngressRule {
	rules := make([]networkingv1.IngressRule, 0, len(hosts))
	for _, host := range hosts {
		rule := networkingv1.IngressRule{
			Host: host,
			IngressRuleValue: networkingv1.IngressRuleValue{
				HTTP: &networkingv1.HTTPIngressRuleValue{
					Paths: []networkingv1.HTTPIngressPath{
						{
							Path: "/",
							Backend: networkingv1.IngressBackend{
								Service: &networkingv1.IngressServiceBackend{
									Name: mattermost.Name,
									Port: networkingv1.ServiceBackendPort{
										Number: 8065,
									},
								},
							},
							PathType: &defaultIngressPathType,
						},
					},
				},
			},
		}
		rules = append(rules, rule)
	}

	return rules
}

// GenerateDeploymentV1Beta returns the deployment for Mattermost app.
func GenerateDeploymentV1Beta(mattermost *mmv1beta.Mattermost, db DatabaseConfig, fileStore FileStoreConfig, deploymentName, ingressHost, serviceAccountName, containerImage string) *appsv1.Deployment {
	// DB
	// The DatabaseConfig decides what to inject; unmanaged databases use a
	// no-op config (UnmanagedDBConfig) that returns nothing, so no operator
	// injection happens for them.
	var envVarDB []corev1.EnvVar
	var initContainers []corev1.Container
	if db != nil {
		envVarDB = db.EnvVars(mattermost)
		initContainers = db.InitContainers(mattermost)
	}

	// Base volumes
	volumes := append([]corev1.Volume(nil), mattermost.Spec.Volumes...)
	volumeMounts := append([]corev1.VolumeMount(nil), mattermost.Spec.VolumeMounts...)

	pluginV2Enabled := mattermost.PluginV2Enabled()
	if pluginV2Enabled {
		volumes, volumeMounts = addPluginV2Volumes(mattermost, volumes, volumeMounts)
	}

	// File Store
	envVarFileStore := fileStore.EnvVars(mattermost)
	fsVolumes, fsVmounts := fileStore.Volumes(mattermost)
	volumes = append(volumes, fsVolumes...)
	volumeMounts = append(volumeMounts, fsVmounts...)
	initContainers = append(initContainers, fileStore.InitContainers(mattermost)...)
	containerPorts := []corev1.ContainerPort{
		{
			ContainerPort: 8065,
			Name:          "app",
		},
		{
			ContainerPort: 8067,
			Name:          "metrics",
		},
	}

	// Extensions
	if mattermost.Spec.PodExtensions.InitContainers != nil {
		initContainers = append(initContainers, mattermost.Spec.PodExtensions.InitContainers...)
	}
	if mattermost.Spec.PodExtensions.ContainerPorts != nil {
		containerPorts = append(containerPorts, mattermost.Spec.PodExtensions.ContainerPorts...)
	}

	isGatewayPort := func(p corev1.ContainerPort) bool { return p.ContainerPort == pluginres.PortCoreGateway }
	if pluginV2Enabled && !slices.ContainsFunc(containerPorts, isGatewayPort) {
		containerPorts = append(containerPorts, corev1.ContainerPort{
			ContainerPort: pluginres.PortCoreGateway,
			Name:          "plugin-gateway",
		})
	}

	// TODO: DB setup job is temporarily disabled as `mattermost version` command
	// does not account for the custom configuration
	// Add init container to wait for DB setup job to complete
	// initContainers = append(initContainers, waitForSetupJobContainer())

	// ES section vars
	envVarES := []corev1.EnvVar{}
	if mattermost.Spec.ElasticSearch.Host != "" {
		envVarES = elasticSearchEnvVars(
			mattermost.Spec.ElasticSearch.Host,
			mattermost.Spec.ElasticSearch.UserName,
			mattermost.Spec.ElasticSearch.Password,
		)
	}

	// General settings
	enableClustering := mattermost.Spec.Replicas != nil && *mattermost.Spec.Replicas > 1
	envVarGeneral := generalMattermostEnvVarsForReplicas(siteURLFromHost(ingressHost), enableClustering)

	// Determine max file size
	bodySize := strconv.Itoa(defaultMaxFileSize * sizeMB)
	if !mattermost.Spec.UseServiceLoadBalancer {
		bodySize = determineMaxBodySize(mattermost.GetIngresAnnotations(), bodySize)
	}
	envVarGeneral = append(envVarGeneral, corev1.EnvVar{
		Name:  "MM_FILESETTINGS_MAXFILESIZE",
		Value: bodySize,
	})

	// Apply optional job server settings
	if mattermost.Spec.JobServer != nil && mattermost.Spec.JobServer.DedicatedJobServer {
		envVarGeneral = append(envVarGeneral, corev1.EnvVar{
			Name:  "MM_JOBSETTINGS_RUNJOBS",
			Value: "false",
		})
	}

	if pluginV2Enabled {
		envVarGeneral = append(envVarGeneral, pluginV2EnvVars()...)
	}

	// Prepare annotations
	podAnnotations := map[string]string{}

	// Set user specified annotations
	if mattermost.Spec.PodTemplate != nil && mattermost.Spec.PodTemplate.ExtraAnnotations != nil {
		podAnnotations = mattermost.Spec.PodTemplate.ExtraAnnotations
	}

	// Mattermost License
	if len(mattermost.Spec.LicenseSecret) != 0 {
		env, vMount, volume, annotations := mattermostLicenceConfig(mattermost.Spec.LicenseSecret)
		envVarGeneral = append(envVarGeneral, env)
		volumeMounts = append(volumeMounts, vMount)
		volumes = append(volumes, volume)
		// Add prometheus annotations, overwriting user specified if needed
		for k, v := range annotations {
			podAnnotations[k] = v
		}
	}

	// Concat EnvVars
	envVars := []corev1.EnvVar{}
	envVars = append(envVars, envVarDB...)
	envVars = append(envVars, envVarFileStore...)
	envVars = append(envVars, envVarES...)
	envVars = append(envVars, envVarGeneral...)

	// Merge our custom env vars in.
	envVars = mergeEnvVars(envVars, mattermost.Spec.MattermostEnv)

	maxUnavailable := intstr.FromInt(defaultMaxUnavailable)
	maxSurge := intstr.FromInt(defaultMaxSurge)

	liveness, readiness := setProbes(mattermost.Spec.Probes.LivenessProbe, mattermost.Spec.Probes.ReadinessProbe)

	var containerSecurityContext *corev1.SecurityContext
	var podSecurityContext *corev1.PodSecurityContext
	if mattermost.Spec.PodTemplate != nil {
		containerSecurityContext = mattermost.Spec.PodTemplate.ContainerSecurityContext
		podSecurityContext = mattermost.Spec.PodTemplate.SecurityContext
	}

	// Deployment template
	revisionHistoryLimit := pkgUtils.NewInt32(defaultRevHistoryLimit)
	if mattermost.Spec.DeploymentTemplate != nil && mattermost.Spec.DeploymentTemplate.RevisionHistoryLimit != nil {
		revisionHistoryLimit = mattermost.Spec.DeploymentTemplate.RevisionHistoryLimit
	}

	// Default deployment strategy
	deploymentStrategy := appsv1.DeploymentStrategy{
		Type: appsv1.RollingUpdateDeploymentStrategyType,
		RollingUpdate: &appsv1.RollingUpdateDeployment{
			MaxUnavailable: &maxUnavailable,
			MaxSurge:       &maxSurge,
		},
	}

	// Override if the deployment type is not RollingUpdate and the strategy
	// type is valid.
	if mattermost.Spec.DeploymentTemplate != nil && mattermost.Spec.DeploymentTemplate.DeploymentStrategyType != "" {
		switch mattermost.Spec.DeploymentTemplate.DeploymentStrategyType {
		case appsv1.RecreateDeploymentStrategyType:
			deploymentStrategy = appsv1.DeploymentStrategy{
				Type: appsv1.RecreateDeploymentStrategyType,
			}
		}
	}

	// Custom container command
	command := []string{"mattermost"}
	if mattermost.Spec.PodTemplate != nil && mattermost.Spec.PodTemplate.Command != nil {
		command = mattermost.Spec.PodTemplate.Command
	}

	// Requests from plugins may still arrive while the endpoint is being removed.
	var lifecycle *corev1.Lifecycle
	if pluginV2Enabled {
		lifecycle = &corev1.Lifecycle{
			PreStop: &corev1.LifecycleHandler{
				Sleep: &corev1.SleepAction{Seconds: defaultCorePreStopSec},
			},
		}
	}

	containers := []corev1.Container{
		{
			Name:                     mattermostv1alpha1.MattermostAppContainerName,
			Image:                    containerImage,
			ImagePullPolicy:          mattermost.Spec.ImagePullPolicy,
			TerminationMessagePolicy: corev1.TerminationMessageFallbackToLogsOnError,
			Command:                  command,
			Env:                      envVars,
			Ports:                    containerPorts,
			ReadinessProbe:           readiness,
			LivenessProbe:            liveness,
			Lifecycle:                lifecycle,
			VolumeMounts:             volumeMounts,
			Resources:                mattermost.Spec.Scheduling.Resources,
			SecurityContext:          containerSecurityContext,
		},
	}

	// Final container extensions
	if mattermost.Spec.PodExtensions.SidecarContainers != nil {
		containers = append(containers, mattermost.Spec.PodExtensions.SidecarContainers...)
	}

	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:            deploymentName,
			Namespace:       mattermost.Namespace,
			Labels:          mattermost.MattermostLabels(deploymentName),
			OwnerReferences: MattermostOwnerReference(mattermost),
		},
		Spec: appsv1.DeploymentSpec{
			Strategy:             deploymentStrategy,
			RevisionHistoryLimit: revisionHistoryLimit,
			Replicas:             mattermost.Spec.Replicas,
			Selector: &metav1.LabelSelector{
				MatchLabels: mmv1beta.MattermostSelectorLabels(deploymentName),
			},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels:      mattermost.MattermostPodLabels(deploymentName),
					Annotations: podAnnotations,
				},
				Spec: corev1.PodSpec{
					ServiceAccountName: serviceAccountName,
					InitContainers:     initContainers,
					Containers:         containers,
					ImagePullSecrets:   mattermost.Spec.ImagePullSecrets,
					Volumes:            volumes,
					DNSConfig:          mattermost.Spec.DNSConfig,
					DNSPolicy:          mattermost.Spec.DNSPolicy,
					Affinity:           mattermost.Spec.Scheduling.Affinity,
					NodeSelector:       mattermost.Spec.Scheduling.NodeSelector,
					Tolerations:        mattermost.Spec.Scheduling.Tolerations,
					SecurityContext:    podSecurityContext,
				},
			},
		},
	}
}

// addPluginV2Volumes mounts the plugin registry and the gateway certificate. Neither is optional,
// because Mattermost does not start with Plugin v2 turned on and one of them missing. A volume or
// mount from the spec with the same name wins.
func addPluginV2Volumes(mattermost *mmv1beta.Mattermost, volumes []corev1.Volume, mounts []corev1.VolumeMount) ([]corev1.Volume, []corev1.VolumeMount) {
	for _, v := range []struct {
		name, mountPath string
		source          corev1.VolumeSource
	}{
		{pluginres.PluginRegistryVolumeName, pluginres.MountPathPluginRegistry, corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: mmv2alpha1.RegistryConfigMapName(mattermost.Name)},
			},
		}},
		{pluginres.CoreGatewayTLSVolumeName, pluginres.MountPathCoreGatewayTLS, corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{SecretName: mmv2alpha1.CoreGatewayTLSSecretName(mattermost.Name)},
		}},
	} {
		if !slices.ContainsFunc(volumes, func(existing corev1.Volume) bool { return existing.Name == v.name }) {
			volumes = append(volumes, corev1.Volume{Name: v.name, VolumeSource: v.source})
		}
		if !slices.ContainsFunc(mounts, func(existing corev1.VolumeMount) bool { return existing.Name == v.name }) {
			mounts = append(mounts, corev1.VolumeMount{Name: v.name, MountPath: v.mountPath, ReadOnly: true})
		}
	}
	return volumes, mounts
}

func pluginV2EnvVars() []corev1.EnvVar {
	return []corev1.EnvVar{
		{Name: "MM_PLUGINSETTINGS_ENABLEPLUGINV2", Value: "true"},
		{Name: "MM_PLUGINSETTINGS_PLUGINV2GATEWAYLISTENADDRESS", Value: fmt.Sprintf(":%d", pluginres.PortCoreGateway)},
		{Name: "MM_PLUGINSETTINGS_PLUGINV2GATEWAYTLSDIR", Value: pluginres.MountPathCoreGatewayTLS},
		{Name: "MM_PLUGINSETTINGS_PLUGINV2REGISTRYPATH", Value: pluginres.MountPathPluginRegistry + "/" + pluginres.RegistryYAMLKey},
	}
}

// GenerateJobServerDeploymentV1Beta returns the deployment for Mattermost app dedicated job server.
func GenerateJobServerDeploymentV1Beta(mattermost *mmv1beta.Mattermost, db DatabaseConfig, fileStore FileStoreConfig, deploymentName, ingressHost, serviceAccountName, containerImage string) *appsv1.Deployment {
	deployment := GenerateDeploymentV1Beta(
		mattermost,
		db,
		fileStore,
		mattermost.Name,
		mattermost.GetIngressHost(),
		mattermost.Name,
		mattermost.GetImageName(),
	)

	// Apply metadata overrides for dedicated job server configuration.
	deployment.Name = fmt.Sprintf("%s-jobserver", deploymentName)
	replicas := int32(1)
	deployment.Spec.Replicas = &replicas
	deployment.Spec.Template.ObjectMeta.Labels = mattermost.MattermostJobServerPodLabels(deploymentName)
	deployment.Spec.Selector.MatchLabels = mattermost.MattermostJobServerPodLabels(deploymentName)

	// Apply dedicated job server container configuration to existing
	// Mattermost container configuration.
	mattermostContainer := deployment.Spec.Template.Spec.Containers[0]
	mattermostContainer.Name = mmv1beta.MattermostJobServerContainerName
	mattermostContainer.Command = []string{"mattermost", "jobserver"}
	mattermostContainer.Ports = nil
	mattermostContainer.LivenessProbe = nil
	mattermostContainer.ReadinessProbe = nil

	if mattermost.Spec.JobServer != nil {
		if mattermost.Spec.JobServer.Resources != nil {
			mattermostContainer.Resources = *mattermost.Spec.JobServer.Resources
		}
		if mattermost.Spec.JobServer.EnableHealthProbe {
			healthPort := int32(8068)
			if mattermost.Spec.JobServer.HealthPort > 0 {
				healthPort = mattermost.Spec.JobServer.HealthPort
			}
			mattermostContainer.Command = append(mattermostContainer.Command, fmt.Sprintf("--health-address=:%d", healthPort))
			mattermostContainer.Ports = []corev1.ContainerPort{
				{
					Name:          "health",
					ContainerPort: healthPort,
				},
			}
			mattermostContainer.LivenessProbe = &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/livez",
						Port: intstr.FromInt32(healthPort),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       10,
				TimeoutSeconds:      3,
				FailureThreshold:    3,
			}
		}
	}

	deployment.Spec.Template.Spec.Containers = []corev1.Container{mattermostContainer}

	return deployment
}

// GenerateSecretV1Beta returns the secret for Mattermost
func GenerateSecretV1Beta(mattermost *mmv1beta.Mattermost, secretName string, labels map[string]string, values map[string][]byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Labels:          labels,
			Name:            secretName,
			Namespace:       mattermost.Namespace,
			OwnerReferences: MattermostOwnerReference(mattermost),
		},
		Data: values,
	}
}

// GenerateServiceAccountV1Beta returns the Service Account for Mattermost
func GenerateServiceAccountV1Beta(mattermost *mmv1beta.Mattermost, saName string) *corev1.ServiceAccount {
	return &corev1.ServiceAccount{
		ObjectMeta: metav1.ObjectMeta{
			Name:            saName,
			Namespace:       mattermost.Namespace,
			OwnerReferences: MattermostOwnerReference(mattermost),
		},
	}
}

// GenerateRoleV1Beta returns the Role for Mattermost
func GenerateRoleV1Beta(mattermost *mmv1beta.Mattermost, roleName string) *rbacv1.Role {
	return &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{
			Name:            roleName,
			Namespace:       mattermost.Namespace,
			OwnerReferences: MattermostOwnerReference(mattermost),
		},
		Rules: mattermostRolePermissions(mattermost.Spec.PluginV2 != nil && mattermost.Spec.PluginV2.Enabled),
	}
}

func mattermostRolePermissions(pluginV2Enabled bool) []rbacv1.PolicyRule {
	rules := []rbacv1.PolicyRule{
		{
			Verbs:         []string{"get", "list", "watch"},
			APIGroups:     []string{"batch"},
			Resources:     []string{"jobs"},
			ResourceNames: []string{SetupJobName},
		},
	}
	if pluginV2Enabled {
		rules = append(rules, rbacv1.PolicyRule{
			Verbs:     []string{"get", "list", "watch"},
			APIGroups: []string{"discovery.k8s.io"},
			Resources: []string{"endpointslices"},
		})
	}
	return rules
}

// GenerateRoleBindingV1Beta returns the RoleBinding for Mattermost
func GenerateRoleBindingV1Beta(mattermost *mmv1beta.Mattermost, roleName, saName string) *rbacv1.RoleBinding {
	return &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:            roleName,
			Namespace:       mattermost.Namespace,
			OwnerReferences: MattermostOwnerReference(mattermost),
		},
		Subjects: []rbacv1.Subject{
			{Kind: "ServiceAccount", Name: saName, Namespace: mattermost.Namespace},
		},
		RoleRef: rbacv1.RoleRef{Kind: "Role", Name: roleName},
	}
}

func MattermostOwnerReference(mattermost *mmv1beta.Mattermost) []metav1.OwnerReference {
	return []metav1.OwnerReference{
		*metav1.NewControllerRef(mattermost, schema.GroupVersionKind{
			Group:   mmv1beta.GroupVersion.Group,
			Version: mmv1beta.GroupVersion.Version,
			Kind:    "Mattermost",
		}),
	}
}

// newService returns semi-finished service with common parts filled.
// Returned service is expected to be completed by the caller.
func newServiceV1Beta(mattermost *mmv1beta.Mattermost, annotations map[string]string) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{
			Labels:          mattermost.MattermostLabels(mattermost.Name),
			Name:            mattermost.Name,
			Namespace:       mattermost.Namespace,
			OwnerReferences: MattermostOwnerReference(mattermost),
			Annotations:     annotations,
		},
		Spec: corev1.ServiceSpec{
			Selector:                 mmv1beta.MattermostSelectorLabels(mattermost.Name),
			PublishNotReadyAddresses: true,
		},
	}
}

func mattermostLicenceConfig(secret string) (corev1.EnvVar, corev1.VolumeMount, corev1.Volume, map[string]string) {
	envVar := corev1.EnvVar{
		Name:  "MM_SERVICESETTINGS_LICENSEFILELOCATION",
		Value: "/mattermost-license/license",
	}
	volumeMount := corev1.VolumeMount{
		MountPath: "/mattermost-license",
		Name:      "mattermost-license",
		ReadOnly:  true,
	}
	volume := corev1.Volume{
		Name: "mattermost-license",
		VolumeSource: corev1.VolumeSource{
			Secret: &corev1.SecretVolumeSource{
				SecretName: secret,
			},
		},
	}
	annotations := map[string]string{
		"prometheus.io/scrape": "true",
		"prometheus.io/path":   "/metrics",
		"prometheus.io/port":   "8067",
	}
	return envVar, volumeMount, volume, annotations
}
