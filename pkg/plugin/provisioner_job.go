// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package plugin

import (
	"fmt"
	"strconv"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
)

// NeedsProvisionerJob returns true when the Operator must run a short-lived Provisioner Job
// to invoke mm_provision, run adopt, and write the plugin DB Secret (Mode 4 installer trust boundary).
// Returns false for tier: none, DBA/Vault/CNPG existingSecret, or externalDsnSecret.
func NeedsProvisionerJob(p *mmv2alpha1.MattermostPlugin) bool {
	if !p.RequiresDatabase() {
		return false
	}
	if p.Spec.Database.ExistingSecret != "" || p.Spec.Database.ExternalDsnSecret != "" {
		return false
	}
	if p.Spec.Database.Provisioner == nil || p.Spec.Database.Provisioner.Image == "" {
		return false
	}
	return true
}

// BuildProvisionerJob builds the short-lived per-installation Provisioner Job for initial
// Mode 4 dynamic DB provisioning (zero Core K8s RBAC).
func BuildProvisionerJob(p *mmv2alpha1.MattermostPlugin, generation int64) *batchv1.Job {
	return BuildProvisionerActionJob(p, generation, ProvisionerActionEnsure, "a")
}

// BuildProvisionerActionJob builds a short-lived Provisioner Job for a specific gatekeeper action:
// "ensure" (initial install), "rotate" (plugin_set_login + adopt on inactive slot), or "disable" (plugin_disable_login).
func BuildProvisionerActionJob(p *mmv2alpha1.MattermostPlugin, generation int64, action, slot string) *batchv1.Job {
	if !NeedsProvisionerJob(p) {
		return nil
	}
	prov := p.Spec.Database.Provisioner
	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	jobName := fmt.Sprintf("%s-provision-g%d", resName, generation)
	if action != "" && action != ProvisionerActionEnsure {
		jobName = fmt.Sprintf("%s-%s-%s-g%d", resName, action, slot, generation)
	}

	backoffLimit := int32(3)
	ttlSeconds := int32(3600)
	runAsNonRoot := true
	readOnlyRootFS := true
	allowPrivEsc := false
	uid := defaultNonRootUID
	gid := defaultNonRootGID

	env := []corev1.EnvVar{
		{Name: "MM_PROVISION_ACTION", Value: action},
		{Name: "MM_PROVISION_SLOT", Value: slot},
		{Name: "MM_PROVISION_PLUGIN_ID", Value: p.Spec.PluginID},
		{Name: "MM_PROVISION_PG_SLUG", Value: mmv2alpha1.PGSlug(p.Spec.PluginID)},
		{Name: "MM_PROVISION_DB_TIER", Value: string(p.EffectiveDatabaseTier())},
		{Name: "MM_PROVISION_TARGET_SECRET", Value: mmv2alpha1.DBSecretName(p.Spec.PluginID)},
		{Name: "MM_PROVISION_TARGET_NAMESPACE", Value: p.Namespace},
		{Name: "MM_PROVISION_MAX_OPEN_CONNS", Value: strconv.FormatInt(int64(p.Spec.Database.MaxOpenConns), 10)},
	}
	if prov.CoreDBSecretName != "" {
		env = append(env, corev1.EnvVar{
			Name: "MM_PROVISION_CORE_DB_DSN",
			ValueFrom: &corev1.EnvVarSource{
				SecretKeyRef: &corev1.SecretKeySelector{
					LocalObjectReference: corev1.LocalObjectReference{Name: prov.CoreDBSecretName},
					Key:                  "DB_CONNECTION_STRING",
				},
			},
		})
	}

	labels := ResourceLabels(p)
	labels[LabelAppComponent] = "db-provisioner"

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
				Spec: corev1.PodSpec{
					RestartPolicy:      corev1.RestartPolicyOnFailure,
					ServiceAccountName: prov.ServiceAccountName,
					SecurityContext: &corev1.PodSecurityContext{
						RunAsNonRoot: &runAsNonRoot,
						RunAsUser:    &uid,
						RunAsGroup:   &gid,
						SeccompProfile: &corev1.SeccompProfile{
							Type: corev1.SeccompProfileTypeRuntimeDefault,
						},
					},
					Containers: []corev1.Container{
						{
							Name:            "provisioner",
							Image:           prov.Image,
							ImagePullPolicy: p.Spec.ImagePullPolicy,
							Env:             env,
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
						},
					},
				},
			},
		},
	}
}
