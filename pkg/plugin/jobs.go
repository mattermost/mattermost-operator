// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

const (
	EnvPluginLifecycleHook  = "MM_PLUGIN_LIFECYCLE_HOOK"
	EnvNetPolBlockedTargets = "MM_NETPOL_BLOCKED_TARGETS"
)

// BuildOnInstallJob builds the cluster-once OnInstall Job (expand-and-contract migrations +
// side-by-side webapp asset upload per §4.2). Returns nil when spec.onInstall is disabled.
func BuildOnInstallJob(p *mmv2alpha1.MattermostPlugin, tlsSecretName, dbSecretName string) *batchv1.Job {
	if p.Spec.OnInstall == nil || !p.Spec.OnInstall.Enabled {
		return nil
	}

	dep := BuildDeployment(p, tlsSecretName, dbSecretName)
	podSpec := *dep.Spec.Template.Spec.DeepCopy()
	podSpec.RestartPolicy = corev1.RestartPolicyOnFailure

	// Strip serving probes/preStop and inject OnInstall lifecycle hook env var.
	c := &podSpec.Containers[0]
	c.LivenessProbe = nil
	c.ReadinessProbe = nil
	c.Lifecycle = nil
	c.Ports = nil
	if len(p.Spec.OnInstall.Command) > 0 {
		c.Command = append([]string(nil), p.Spec.OnInstall.Command...)
	}
	c.Env = append(c.Env, corev1.EnvVar{Name: EnvPluginLifecycleHook, Value: "on_install"})

	bundleHash := ""
	if p.Spec.Bundle != nil {
		bundleHash = p.Spec.Bundle.BundleSHA256
	}
	sum := sha256.Sum256([]byte(p.Spec.Image + "|" + bundleHash + "|" + p.Spec.OnInstall.Revision))
	hashSuffix := hex.EncodeToString(sum[:4])
	jobName := fmt.Sprintf("%s-install-%s", mmv2alpha1.ResourceName(p.Spec.PluginID), hashSuffix)

	backoffLimit := int32(3)
	ttlSeconds := int32(3600)
	labels := ResourceLabels(p)
	labels[LabelAppComponent] = "on-install"

	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      jobName,
			Namespace: p.Namespace,
			Labels:    labels,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoffLimit,
			TTLSecondsAfterFinished: &ttlSeconds,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels,
				},
				Spec: podSpec,
			},
		},
	}
}

// BuildNetworkPolicySelfTestJob constructs an optional short-lived Job carrying the plugin's
// exact pod selector labels so CNI NetworkPolicy enforcement can be verified in-cluster (§1 Mode 4).
func BuildNetworkPolicySelfTestJob(p *mmv2alpha1.MattermostPlugin) *batchv1.Job {
	if p.Spec.NetworkPolicy.SelfTest == nil || !p.Spec.NetworkPolicy.SelfTest.Enabled || p.Spec.NetworkPolicy.SelfTest.Image == "" {
		return nil
	}

	st := p.Spec.NetworkPolicy.SelfTest
	backoffLimit := int32(0)
	ttlSeconds := int32(600)
	automount := false
	runAsNonRoot := true
	readOnlyRootFS := true
	allowPrivEsc := false
	uid := defaultNonRootUID
	gid := defaultNonRootGID

	// Must carry SelectorLabels(p) so the plugin's NetworkPolicy selects this probe pod.
	labels := ResourceLabels(p)
	labels[LabelAppComponent] = "netpol-selftest"

	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resName + "-netpol-selftest",
			Namespace: p.Namespace,
			Labels:    labels,
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:            &backoffLimit,
			TTLSecondsAfterFinished: &ttlSeconds,
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: labels,
				},
				Spec: corev1.PodSpec{
					ServiceAccountName:           resName,
					AutomountServiceAccountToken: &automount,
					RestartPolicy:                corev1.RestartPolicyNever,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot:   &runAsNonRoot,
						RunAsUser:      &uid,
						RunAsGroup:     &gid,
						SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
					},
					Containers: []corev1.Container{
						{
							Name:            "selftest",
							Image:           st.Image,
							ImagePullPolicy: p.Spec.ImagePullPolicy,
							Env: []corev1.EnvVar{
								{Name: EnvNetPolBlockedTargets, Value: strings.Join(st.BlockedTargets, ",")},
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
						},
					},
				},
			},
		},
	}
}
