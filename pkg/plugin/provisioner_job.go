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

// AnnotationProvisionedFor records on a Provisioner Job what ProvisionedFor returned for it.
const AnnotationProvisionedFor = "mattermost.com/provisioned-for"

// ProvisionedFor identifies the roles and grants the plugin needs. When it changes, the plugin
// must be provisioned again.
func ProvisionedFor(p *mmv2alpha1.MattermostPlugin) string {
	return fmt.Sprintf("%s/%s", p.EffectiveRuntime(), p.DatabaseAccess())
}

// NeedsProvisionerJob reports whether the Operator must provision the plugin database itself,
// i.e. the plugin needs one and no pre-provisioned or external DSN Secret was given.
func NeedsProvisionerJob(p *mmv2alpha1.MattermostPlugin) bool {
	db := p.Spec.Database
	return p.RequiresDatabase() && db.ExistingSecret == "" && db.ExternalDsnSecret == "" &&
		db.Provisioner != nil && db.Provisioner.Image != ""
}

// BuildProvisionerJob builds the Job for initial provisioning. Running it as a Job keeps
// Core free of any Kubernetes RBAC.
func BuildProvisionerJob(p *mmv2alpha1.MattermostPlugin, generation int64, slot string) *batchv1.Job {
	return BuildProvisionerActionJob(p, generation, ProvisionerActionEnsure, slot)
}

// BuildProvisionerActionJob builds a Provisioner Job for one gatekeeper action: ensure
// (initial install), rotate (new login on the inactive slot) or disable (old login).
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

	env := []corev1.EnvVar{
		{Name: "MM_PROVISION_ACTION", Value: action},
		{Name: "MM_PROVISION_SLOT", Value: slot},
		{Name: "MM_PROVISION_PLUGIN_ID", Value: p.Spec.PluginID},
		{Name: "MM_PROVISION_PG_SLUG", Value: mmv2alpha1.PGSlug(p.Spec.PluginID)},
		{Name: "MM_PROVISION_DB_ACCESS", Value: string(p.DatabaseAccess())},
		{Name: "MM_PROVISION_OWN_SCHEMA", Value: strconv.FormatBool(p.EffectiveRuntime() == mmv2alpha1.PluginRuntimeNative)},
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
			Name:        jobName,
			Namespace:   p.Namespace,
			Labels:      labels,
			Annotations: map[string]string{AnnotationProvisionedFor: ProvisionedFor(p)},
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
					SecurityContext:    restrictedPodSecurityContext(),
					Containers: []corev1.Container{
						{
							Name:            "provisioner",
							Image:           prov.Image,
							ImagePullPolicy: p.Spec.ImagePullPolicy,
							Env:             env,
							SecurityContext: restrictedSecurityContext(),
						},
					},
				},
			},
		},
	}
}
