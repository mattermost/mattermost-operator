// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"errors"
	"fmt"
	"slices"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
	plugintls "github.com/mattermost/mattermost-operator/pkg/plugin/tls"
)

// The gateway's Service name and certificate name contain only the namespace.
var errGatewayInUse = errors.New("only one Mattermost installation in a namespace can use Plugin v2")

// ReconcileCoreGateway creates everything Core needs to start its Plugin v2 gateway: the Service,
// the CA, the gateway certificate and the plugin registry. It does not depend on any plugin,
// because the first plugin of a console installation arrives through the running gateway.
func ReconcileCoreGateway(ctx context.Context, c client.Client, scheme *runtime.Scheme, mm *mmv1beta.Mattermost) error {
	r := &MattermostPluginReconciler{Client: c, Scheme: scheme}
	if _, err := r.reconcileCoreGateway(ctx, mm); err != nil {
		return err
	}
	if err := r.reconcileRegistryConfigMap(ctx, mm); err != nil {
		return fmt.Errorf("reconcile registry ConfigMap: %w", err)
	}
	return nil
}

func (r *MattermostPluginReconciler) reconcileCoreGateway(ctx context.Context, mm *mmv1beta.Mattermost) (*plugintls.CABundle, error) {
	if err := r.reconcileCoreGatewayService(ctx, mm); err != nil {
		return nil, fmt.Errorf("reconcile core gateway service: %w", err)
	}
	ca, err := r.reconcileCA(ctx, mm)
	if err != nil {
		return nil, fmt.Errorf("reconcile plugin CA: %w", err)
	}
	if err = r.reconcileCoreGatewayTLS(ctx, mm, ca); err != nil {
		return nil, fmt.Errorf("reconcile core gateway TLS: %w", err)
	}
	return ca, nil
}

func (r *MattermostPluginReconciler) reconcileCoreGatewayService(ctx context.Context, mm *mmv1beta.Mattermost) error {
	desired := pluginres.BuildCoreGatewayService(mm)
	existing := &corev1.Service{}
	if err := r.Get(ctx, client.ObjectKeyFromObject(desired), existing); client.IgnoreNotFound(err) != nil {
		return err
	}
	if owner := metav1.GetControllerOf(existing); owner != nil && owner.UID != mm.UID {
		return fmt.Errorf("%w: Service %s belongs to %s %q", errGatewayInUse, desired.Name, owner.Kind, owner.Name)
	}
	return r.apply(ctx, mm, desired, existing, func() {
		existing.Spec.Selector = desired.Spec.Selector
		existing.Spec.Ports = desired.Spec.Ports
		existing.Labels = desired.Labels
	})
}

func (r *MattermostPluginReconciler) reconcileCA(ctx context.Context, mm *mmv1beta.Mattermost) (*plugintls.CABundle, error) {
	caName := mmv2alpha1.CASecretName(mm.Name)
	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: caName, Namespace: mm.Namespace}, existing)
	if err == nil {
		return plugintls.ParseCABundle(existing.Data)
	}
	if !k8sErrors.IsNotFound(err) {
		return nil, err
	}

	ca, err := plugintls.GenerateCA("mattermost-plugin-ca", r.now(), plugintls.DefaultCAValidity)
	if err != nil {
		return nil, err
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      caName,
			Namespace: mm.Namespace,
			Labels:    mmv1beta.MattermostResourceLabels(mm.Name),
		},
		Type: corev1.SecretTypeOpaque,
		Data: ca.SecretData(),
	}
	if err := r.createOwned(ctx, mm, secret); err != nil {
		return nil, err
	}
	return ca, nil
}

func (r *MattermostPluginReconciler) reconcileCoreGatewayTLS(ctx context.Context, mm *mmv1beta.Mattermost, ca *plugintls.CABundle) error {
	key := types.NamespacedName{Name: mmv2alpha1.CoreGatewayTLSSecretName(mm.Name), Namespace: mm.Namespace}
	_, err := r.ensureLeafSecret(ctx, mm, key, mmv1beta.MattermostResourceLabels(mm.Name), ca,
		mmv2alpha1.CoreGatewayHost(mm.Namespace), plugintls.DefaultRotateBefore)
	return err
}

func (r *MattermostPluginReconciler) reconcileRegistryConfigMap(ctx context.Context, mm *mmv1beta.Mattermost) error {
	// Read before the plugins are listed, so that a concurrent writer with a newer list causes a
	// conflict here instead of being overwritten.
	existing := &corev1.ConfigMap{}
	key := types.NamespacedName{Name: mmv2alpha1.RegistryConfigMapName(mm.Name), Namespace: mm.Namespace}
	err := r.Get(ctx, key, existing)
	if err != nil && !k8sErrors.IsNotFound(err) {
		return err
	}
	exists := err == nil

	list := &mmv2alpha1.MattermostPluginList{}
	if err = r.List(ctx, list, client.InNamespace(mm.Namespace)); err != nil {
		return err
	}
	matching := slices.DeleteFunc(list.Items, func(p mmv2alpha1.MattermostPlugin) bool {
		return p.Spec.MattermostRef.Name != mm.Name
	})
	desired, err := pluginres.BuildRegistryConfigMap(mm, matching)
	if err != nil {
		return err
	}
	if !exists {
		return r.createOwned(ctx, mm, desired)
	}
	if apiequality.Semantic.DeepEqual(existing.Data, desired.Data) && apiequality.Semantic.DeepEqual(existing.Labels, desired.Labels) {
		return nil
	}
	existing.Data = desired.Data
	existing.Labels = desired.Labels
	return r.Update(ctx, existing)
}

// refreshRegistries renders the existing registries of a namespace again after a plugin was
// deleted. The deleted CR no longer says which installation it belonged to.
func (r *MattermostPluginReconciler) refreshRegistries(ctx context.Context, namespace string) error {
	list := &mmv1beta.MattermostList{}
	if err := r.List(ctx, list, client.InNamespace(namespace)); err != nil {
		return err
	}
	for i := range list.Items {
		mm := &list.Items[i]
		key := types.NamespacedName{Name: mmv2alpha1.RegistryConfigMapName(mm.Name), Namespace: namespace}
		if err := r.Get(ctx, key, &corev1.ConfigMap{}); err != nil {
			if k8sErrors.IsNotFound(err) {
				continue
			}
			return err
		}
		if err := r.reconcileRegistryConfigMap(ctx, mm); err != nil {
			return fmt.Errorf("refresh registry of %s: %w", mm.Name, err)
		}
	}
	return nil
}
