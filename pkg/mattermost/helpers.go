package mattermost

import (
	"fmt"
	"strconv"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

const (
	legacyProbePath    = "/api/v4/system/ping"
	livenessProbePath  = "/livez"
	readinessProbePath = "/readyz"
	startupProbePath   = "/startupz"

	defaultAppPort   = 8065
	defaultProbePort = 8088

	defaultShutdownGraceBufferSeconds = int64(15)
	minShutdownGracePeriodSeconds     = int64(30)
)

// mergeStringMaps inserts (and overwrites) data into receiver map object from
// origin.
func mergeStringMaps(receiver, origin map[string]string) map[string]string {
	if receiver == nil {
		receiver = make(map[string]string)
	}

	if origin == nil {
		return receiver
	}

	for key := range origin {
		receiver[key] = origin[key]
	}

	return receiver
}

// mergeEnvVars takes two sets of env vars and merges them together. This will
// replace env vars that already existed or will append them if they are new.
func mergeEnvVars(original, new []corev1.EnvVar) []corev1.EnvVar {
	for _, newEnvVar := range new {
		var replaced bool

		for originalPos, originalEnvVar := range original {
			if originalEnvVar.Name == newEnvVar.Name {
				original[originalPos] = newEnvVar
				replaced = true
			}
		}

		if !replaced {
			original = append(original, newEnvVar)
		}
	}

	return original
}

func determineMaxBodySize(ingressAnnotations map[string]string, defaultSize string) string {
	size, ok := ingressAnnotations["nginx.ingress.kubernetes.io/proxy-body-size"]
	if !ok {
		return defaultSize
	}

	sizeUnit := size[len(size)-1]
	maxFileSize, _ := strconv.Atoi(size[:len(size)-1])

	switch sizeUnit {
	case 'M', 'm':
		return strconv.Itoa(maxFileSize * sizeMB)
	case 'G', 'g':
		return strconv.Itoa(maxFileSize * sizeGB)
	}

	return defaultSize
}

func setProbes(customLiveness, customReadiness corev1.Probe) (*corev1.Probe, *corev1.Probe) {
	liveness := &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/api/v4/system/ping",
				Port: intstr.FromInt(8065),
			},
		},
		InitialDelaySeconds: 10,
		PeriodSeconds:       10,
		FailureThreshold:    3,
	}

	if customLiveness.ProbeHandler != (corev1.ProbeHandler{}) {
		liveness.ProbeHandler = customLiveness.ProbeHandler
	}

	if customLiveness.InitialDelaySeconds != 0 {
		liveness.InitialDelaySeconds = customLiveness.InitialDelaySeconds
	}

	if customLiveness.PeriodSeconds != 0 {
		liveness.PeriodSeconds = customLiveness.PeriodSeconds
	}

	if customLiveness.TimeoutSeconds != 0 {
		liveness.TimeoutSeconds = customLiveness.TimeoutSeconds
	}

	if customLiveness.FailureThreshold != 0 {
		liveness.FailureThreshold = customLiveness.FailureThreshold
	}

	if customLiveness.SuccessThreshold != 0 {
		liveness.SuccessThreshold = customLiveness.SuccessThreshold
	}

	readiness := &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: "/api/v4/system/ping",
				Port: intstr.FromInt(8065),
			},
		},
		InitialDelaySeconds: 10,
		PeriodSeconds:       5,
		FailureThreshold:    6,
	}

	if customReadiness.ProbeHandler != (corev1.ProbeHandler{}) {
		readiness.ProbeHandler = customReadiness.ProbeHandler
	}

	if customReadiness.InitialDelaySeconds != 0 {
		readiness.InitialDelaySeconds = customReadiness.InitialDelaySeconds
	}

	if customReadiness.PeriodSeconds != 0 {
		readiness.PeriodSeconds = customReadiness.PeriodSeconds
	}

	if customReadiness.TimeoutSeconds != 0 {
		readiness.TimeoutSeconds = customReadiness.TimeoutSeconds
	}

	if customReadiness.FailureThreshold != 0 {
		readiness.FailureThreshold = customReadiness.FailureThreshold
	}

	if customReadiness.SuccessThreshold != 0 {
		readiness.SuccessThreshold = customReadiness.SuccessThreshold
	}

	return liveness, readiness
}

func applyProbeOverrides(base *corev1.Probe, custom corev1.Probe) {
	if custom.ProbeHandler != (corev1.ProbeHandler{}) {
		base.ProbeHandler = custom.ProbeHandler
	}
	if custom.InitialDelaySeconds != 0 {
		base.InitialDelaySeconds = custom.InitialDelaySeconds
	}
	if custom.PeriodSeconds != 0 {
		base.PeriodSeconds = custom.PeriodSeconds
	}
	if custom.TimeoutSeconds != 0 {
		base.TimeoutSeconds = custom.TimeoutSeconds
	}
	if custom.FailureThreshold != 0 {
		base.FailureThreshold = custom.FailureThreshold
	}
	if custom.SuccessThreshold != 0 {
		base.SuccessThreshold = custom.SuccessThreshold
	}
}

func isProbeConfigured(p corev1.Probe) bool {
	return p.ProbeHandler != (corev1.ProbeHandler{}) ||
		p.InitialDelaySeconds != 0 ||
		p.PeriodSeconds != 0 ||
		p.TimeoutSeconds != 0 ||
		p.FailureThreshold != 0 ||
		p.SuccessThreshold != 0
}

func setProbesV1Beta(probes mmv1beta.Probes) (*corev1.Probe, *corev1.Probe, *corev1.Probe) {
	livenessPath := legacyProbePath
	readinessPath := legacyProbePath
	probePort := defaultAppPort
	if probes.UseSplitProbes {
		livenessPath = livenessProbePath
		readinessPath = readinessProbePath
		probePort = defaultProbePort
	}

	liveness := &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: livenessPath,
				Port: intstr.FromInt(probePort),
			},
		},
		InitialDelaySeconds: 10,
		PeriodSeconds:       10,
		FailureThreshold:    3,
	}
	applyProbeOverrides(liveness, probes.LivenessProbe)

	readiness := &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path: readinessPath,
				Port: intstr.FromInt(probePort),
			},
		},
		InitialDelaySeconds: 10,
		PeriodSeconds:       5,
		FailureThreshold:    6,
	}
	applyProbeOverrides(readiness, probes.ReadinessProbe)

	var startup *corev1.Probe
	if probes.UseSplitProbes || isProbeConfigured(probes.StartupProbe) {
		startupPath := legacyProbePath
		if probes.UseSplitProbes {
			startupPath = startupProbePath
		}
		startup = &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path: startupPath,
					Port: intstr.FromInt(probePort),
				},
			},
			InitialDelaySeconds: 10,
			PeriodSeconds:       10,
			FailureThreshold:    30,
		}
		applyProbeOverrides(startup, probes.StartupProbe)
	}

	return liveness, readiness, startup
}

func determineTerminationGracePeriodSeconds(podTemplate *mmv1beta.PodTemplate, envVars []corev1.EnvVar) *int64 {
	if podTemplate != nil && podTemplate.TerminationGracePeriodSeconds != nil {
		v := *podTemplate.TerminationGracePeriodSeconds
		return &v
	}

	var delay, drain, timeout int64
	var configured bool
	for _, env := range envVars {
		switch env.Name {
		case "MM_SERVICESETTINGS_SHUTDOWNDELAYSECONDS":
			if v, err := strconv.ParseInt(env.Value, 10, 64); err == nil && v >= 0 {
				delay = v
				configured = true
			}
		case "MM_SERVICESETTINGS_WEBSOCKETDRAINSECONDS":
			if v, err := strconv.ParseInt(env.Value, 10, 64); err == nil && v >= 0 {
				drain = v
				configured = true
			}
		case "MM_SERVICESETTINGS_SHUTDOWNTIMEOUTSECONDS":
			if v, err := strconv.ParseInt(env.Value, 10, 64); err == nil && v >= 0 {
				timeout = v
				configured = true
			}
		}
	}

	if !configured {
		return nil
	}

	grace := delay + drain + timeout + defaultShutdownGraceBufferSeconds
	if grace < minShutdownGracePeriodSeconds {
		grace = minShutdownGracePeriodSeconds
	}
	return &grace
}

func siteURLFromHost(ingressHost string) string {
	if ingressHost != "" {
		return fmt.Sprintf("https://%s", ingressHost)
	}
	return ""
}
