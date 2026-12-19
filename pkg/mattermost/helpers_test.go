package mattermost

import (
	"testing"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestMergeStringMaps(t *testing.T) {
	tests := []struct {
		name     string
		original map[string]string
		new      map[string]string
		want     map[string]string
	}{
		{
			name:     "nil",
			original: nil,
			new:      nil,
			want:     map[string]string{},
		},
		{
			name:     "empty",
			original: map[string]string{},
			new:      map[string]string{},
			want:     map[string]string{},
		},
		{
			name:     "append",
			original: map[string]string{},
			new:      map[string]string{"key1": "value1"},
			want:     map[string]string{"key1": "value1"},
		},
		{
			name:     "merge",
			original: map[string]string{"key1": "value1"},
			new:      map[string]string{"key1": "value2"},
			want:     map[string]string{"key1": "value2"},
		},
		{
			name:     "append and merge",
			original: map[string]string{"key1": "value1"},
			new:      map[string]string{"key1": "value2", "key2": "value1"},
			want:     map[string]string{"key1": "value2", "key2": "value1"},
		},
		{
			name:     "complex",
			original: map[string]string{"key1": "value1", "key3": "value1"},
			new:      map[string]string{"key1": "value2", "key2": "value1"},
			want:     map[string]string{"key1": "value2", "key2": "value1", "key3": "value1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, mergeStringMaps(tt.original, tt.new))
		})
	}
}

func TestMergeEnvVars(t *testing.T) {
	tests := []struct {
		name     string
		original []corev1.EnvVar
		new      []corev1.EnvVar
		want     []corev1.EnvVar
	}{
		{
			name:     "empty",
			original: []corev1.EnvVar{},
			new:      []corev1.EnvVar{},
			want:     []corev1.EnvVar{},
		},
		{
			name:     "append",
			original: []corev1.EnvVar{},
			new:      []corev1.EnvVar{{Name: "env1", Value: "value1"}},
			want:     []corev1.EnvVar{{Name: "env1", Value: "value1"}},
		},
		{
			name:     "merge",
			original: []corev1.EnvVar{{Name: "env1", Value: "value1"}},
			new:      []corev1.EnvVar{{Name: "env1", Value: "value2"}},
			want:     []corev1.EnvVar{{Name: "env1", Value: "value2"}},
		},
		{
			name:     "append and merge",
			original: []corev1.EnvVar{{Name: "env1", Value: "value1"}},
			new:      []corev1.EnvVar{{Name: "env1", Value: "value2"}, {Name: "env2", Value: "value1"}},
			want:     []corev1.EnvVar{{Name: "env1", Value: "value2"}, {Name: "env2", Value: "value1"}},
		},
		{
			name:     "complex",
			original: []corev1.EnvVar{{Name: "env1", Value: "value1"}, {Name: "env2", Value: "value1"}},
			new:      []corev1.EnvVar{{Name: "env1", Value: "value2"}, {Name: "env3", Value: "value1"}},
			want:     []corev1.EnvVar{{Name: "env1", Value: "value2"}, {Name: "env2", Value: "value1"}, {Name: "env3", Value: "value1"}},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, mergeEnvVars(tt.original, tt.new))
		})
	}
}

func TestDetermineMaxBodySize(t *testing.T) {
	defaultSize := "1000"

	for _, testCase := range []struct {
		description        string
		ingressAnnotations map[string]string
		expectedSize       string
	}{
		{
			description:        "use default size when no annotation",
			ingressAnnotations: nil,
			expectedSize:       defaultSize,
		},
		{
			description: "use default size when cannot parse size",
			ingressAnnotations: map[string]string{
				"nginx.ingress.kubernetes.io/proxy-body-size": "nan",
			},
			expectedSize: defaultSize,
		},
		{
			description: "use default size when unit not recognized",
			ingressAnnotations: map[string]string{
				"nginx.ingress.kubernetes.io/proxy-body-size": "800K",
			},
			expectedSize: defaultSize,
		},
		{
			description: "use GB size when lowercase 'g'",
			ingressAnnotations: map[string]string{
				"nginx.ingress.kubernetes.io/proxy-body-size": "1g",
			},
			expectedSize: "1048576000",
		},
		{
			description: "use GB size when capital 'G",
			ingressAnnotations: map[string]string{
				"nginx.ingress.kubernetes.io/proxy-body-size": "1G",
			},
			expectedSize: "1048576000",
		},
		{
			description: "use MB size when lowercase 'm",
			ingressAnnotations: map[string]string{
				"nginx.ingress.kubernetes.io/proxy-body-size": "10m",
			},
			expectedSize: "10485760",
		},
		{
			description: "use MB size when capital 'M",
			ingressAnnotations: map[string]string{
				"nginx.ingress.kubernetes.io/proxy-body-size": "10M",
			},
			expectedSize: "10485760",
		},
	} {
		t.Run(testCase.description, func(t *testing.T) {
			size := determineMaxBodySize(testCase.ingressAnnotations, defaultSize)
			assert.Equal(t, testCase.expectedSize, size)
		})
	}
}

func TestSetProbes(t *testing.T) {
	tests := []struct {
		name            string
		customLiveness  corev1.Probe
		customReadiness corev1.Probe
		wantLiveness    *corev1.Probe
		wantReadiness   *corev1.Probe
	}{
		{
			name:            "No Custom probes",
			customLiveness:  corev1.Probe{},
			customReadiness: corev1.Probe{},
			wantLiveness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       10,
				FailureThreshold:    3,
			},
			wantReadiness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       5,
				FailureThreshold:    6,
			},
		},
		{
			name: "Only InitialDelaySeconds changed",
			customLiveness: corev1.Probe{
				InitialDelaySeconds: 120,
			},
			customReadiness: corev1.Probe{
				InitialDelaySeconds: 90,
			},
			wantLiveness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 120,
				PeriodSeconds:       10,
				FailureThreshold:    3,
			},
			wantReadiness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 90,
				PeriodSeconds:       5,
				FailureThreshold:    6,
			},
		},
		{
			name: "Different changes for live and readiness",
			customLiveness: corev1.Probe{
				InitialDelaySeconds: 20,
				PeriodSeconds:       20,
			},
			customReadiness: corev1.Probe{
				InitialDelaySeconds: 10,
				FailureThreshold:    10,
			},
			wantLiveness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 20,
				PeriodSeconds:       20,
				FailureThreshold:    3,
			},
			wantReadiness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       5,
				FailureThreshold:    10,
			},
		},
		{
			name: "ProbeHandler changed",
			customLiveness: corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/pong",
						Port: intstr.FromInt(8080),
					},
				},
				InitialDelaySeconds: 120,
			},
			customReadiness: corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/pingpong",
						Port: intstr.FromInt(1234),
					},
				},
			},
			wantLiveness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/pong",
						Port: intstr.FromInt(8080),
					},
				},
				InitialDelaySeconds: 120,
				PeriodSeconds:       10,
				FailureThreshold:    3,
			},
			wantReadiness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/pingpong",
						Port: intstr.FromInt(1234),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       5,
				FailureThreshold:    6,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			liveness, readiness := setProbes(tt.customLiveness, tt.customReadiness)
			require.Equal(t, tt.wantLiveness, liveness)
			require.Equal(t, tt.wantReadiness, readiness)
		})
	}
}

func TestSetProbesV1Beta(t *testing.T) {
	probeGrace := int64(45)
	tests := []struct {
		name          string
		probes        mmv1beta.Probes
		wantLiveness  *corev1.Probe
		wantReadiness *corev1.Probe
		wantStartup   *corev1.Probe
	}{
		{
			name:   "legacy default preserves /api/v4/system/ping and nil startup probe",
			probes: mmv1beta.Probes{},
			wantLiveness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       10,
				FailureThreshold:    3,
			},
			wantReadiness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       5,
				FailureThreshold:    6,
			},
			wantStartup: nil,
		},
		{
			name: "split probes use /livez, /readyz, and /startupz on dedicated probe port 8088",
			probes: mmv1beta.Probes{
				UseSplitProbes: true,
			},
			wantLiveness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/livez",
						Port: intstr.FromInt(8088),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       10,
				TimeoutSeconds:      3,
				FailureThreshold:    3,
			},
			wantReadiness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/readyz",
						Port: intstr.FromInt(8088),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       5,
				TimeoutSeconds:      3,
				FailureThreshold:    2,
			},
			wantStartup: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/startupz",
						Port: intstr.FromInt(8088),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       10,
				TimeoutSeconds:      3,
				FailureThreshold:    30,
			},
		},
		{
			name: "split probes respect custom probePort and overrides",
			probes: mmv1beta.Probes{
				UseSplitProbes: true,
				ProbePort:      9090,
				StartupProbe: corev1.Probe{
					FailureThreshold: 60,
					PeriodSeconds:    5,
				},
			},
			wantLiveness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/livez",
						Port: intstr.FromInt(9090),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       10,
				TimeoutSeconds:      3,
				FailureThreshold:    3,
			},
			wantReadiness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/readyz",
						Port: intstr.FromInt(9090),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       5,
				TimeoutSeconds:      3,
				FailureThreshold:    2,
			},
			wantStartup: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/startupz",
						Port: intstr.FromInt(9090),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       5,
				TimeoutSeconds:      3,
				FailureThreshold:    60,
			},
		},
		{
			name: "custom startup probe without split probes",
			probes: mmv1beta.Probes{
				StartupProbe: corev1.Probe{
					FailureThreshold: 20,
				},
			},
			wantLiveness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       10,
				FailureThreshold:    3,
			},
			wantReadiness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       5,
				FailureThreshold:    6,
			},
			wantStartup: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       10,
				FailureThreshold:    20,
			},
		},
		{
			name: "startup probe terminationGracePeriodSeconds alone enables and copies the probe",
			probes: mmv1beta.Probes{
				StartupProbe: corev1.Probe{
					TerminationGracePeriodSeconds: &probeGrace,
				},
				LivenessProbe: corev1.Probe{
					TerminationGracePeriodSeconds: &probeGrace,
				},
			},
			wantLiveness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds:           10,
				PeriodSeconds:                 10,
				FailureThreshold:              3,
				TerminationGracePeriodSeconds: &probeGrace,
			},
			wantReadiness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       5,
				FailureThreshold:    6,
			},
			wantStartup: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds:           10,
				PeriodSeconds:                 10,
				FailureThreshold:              30,
				TerminationGracePeriodSeconds: &probeGrace,
			},
		},
		{
			name: "readiness probe terminationGracePeriodSeconds is not copied",
			probes: mmv1beta.Probes{
				ReadinessProbe: corev1.Probe{
					TerminationGracePeriodSeconds: &probeGrace,
				},
			},
			wantLiveness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       10,
				FailureThreshold:    3,
			},
			wantReadiness: &corev1.Probe{
				ProbeHandler: corev1.ProbeHandler{
					HTTPGet: &corev1.HTTPGetAction{
						Path: "/api/v4/system/ping",
						Port: intstr.FromInt(8065),
					},
				},
				InitialDelaySeconds: 10,
				PeriodSeconds:       5,
				FailureThreshold:    6,
			},
			wantStartup: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			liveness, readiness, startup := setProbesV1Beta(tt.probes)
			require.Equal(t, tt.wantLiveness, liveness)
			require.Equal(t, tt.wantReadiness, readiness)
			require.Equal(t, tt.wantStartup, startup)
		})
	}
}

func TestDetermineTerminationGracePeriodSeconds(t *testing.T) {
	int64Ptr := func(v int64) *int64 { return &v }

	tests := []struct {
		name        string
		podTemplate *mmv1beta.PodTemplate
		envVars     []corev1.EnvVar
		want        *int64
	}{
		{
			name: "unset uses server defaults (5s delay + 10s drain + 10s timeout + 30s buffer = 55s, floored to 60s)",
			want: int64Ptr(60),
		},
		{
			name: "explicit podTemplate value wins over env vars",
			podTemplate: &mmv1beta.PodTemplate{
				TerminationGracePeriodSeconds: int64Ptr(90),
			},
			envVars: []corev1.EnvVar{
				{Name: "MM_SERVICESETTINGS_SHUTDOWNDELAYSECONDS", Value: "5"},
				{Name: "MM_SERVICESETTINGS_WEBSOCKETDRAINSECONDS", Value: "30"},
				{Name: "MM_SERVICESETTINGS_SHUTDOWNTIMEOUTSECONDS", Value: "15"},
			},
			want: int64Ptr(90),
		},
		{
			name: "explicit podTemplate value below 60s is respected",
			podTemplate: &mmv1beta.PodTemplate{
				TerminationGracePeriodSeconds: int64Ptr(45),
			},
			want: int64Ptr(45),
		},
		{
			name: "partial env var override keeps server defaults for unset vars",
			envVars: []corev1.EnvVar{
				{Name: "MM_SERVICESETTINGS_WEBSOCKETDRAINSECONDS", Value: "30"},
			},
			want: int64Ptr(75),
		},
		{
			name: "computed from shutdown drain env vars with 30s safety buffer",
			envVars: []corev1.EnvVar{
				{Name: "MM_SERVICESETTINGS_SHUTDOWNDELAYSECONDS", Value: "5"},
				{Name: "MM_SERVICESETTINGS_WEBSOCKETDRAINSECONDS", Value: "30"},
				{Name: "MM_SERVICESETTINGS_SHUTDOWNTIMEOUTSECONDS", Value: "15"},
			},
			want: int64Ptr(80),
		},
		{
			name: "small shutdown drain env vars enforce minimum 60s grace period",
			envVars: []corev1.EnvVar{
				{Name: "MM_SERVICESETTINGS_SHUTDOWNDELAYSECONDS", Value: "1"},
				{Name: "MM_SERVICESETTINGS_WEBSOCKETDRAINSECONDS", Value: "1"},
				{Name: "MM_SERVICESETTINGS_SHUTDOWNTIMEOUTSECONDS", Value: "1"},
			},
			want: int64Ptr(60),
		},
		{
			name: "zero shutdown timeout falls back to 10s server default",
			envVars: []corev1.EnvVar{
				{Name: "MM_SERVICESETTINGS_SHUTDOWNDELAYSECONDS", Value: "5"},
				{Name: "MM_SERVICESETTINGS_WEBSOCKETDRAINSECONDS", Value: "30"},
				{Name: "MM_SERVICESETTINGS_SHUTDOWNTIMEOUTSECONDS", Value: "0"},
			},
			want: int64Ptr(75),
		},
		{
			name: "invalid and negative env values are ignored in favor of server defaults",
			envVars: []corev1.EnvVar{
				{Name: "MM_SERVICESETTINGS_SHUTDOWNDELAYSECONDS", Value: "not-a-number"},
				{Name: "MM_SERVICESETTINGS_WEBSOCKETDRAINSECONDS", Value: "-10"},
				{Name: "MM_SERVICESETTINGS_SHUTDOWNTIMEOUTSECONDS", Value: ""},
			},
			want: int64Ptr(60),
		},
		{
			name: "valueFrom env vars have empty Value and fall back to 60s default",
			envVars: []corev1.EnvVar{
				{
					Name: "MM_SERVICESETTINGS_WEBSOCKETDRAINSECONDS",
					ValueFrom: &corev1.EnvVarSource{
						SecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{Name: "shutdown-cfg"},
							Key:                  "ws-drain",
						},
					},
				},
			},
			want: int64Ptr(60),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := determineTerminationGracePeriodSeconds(tt.podTemplate, tt.envVars)
			require.Equal(t, tt.want, got)
		})
	}
}
