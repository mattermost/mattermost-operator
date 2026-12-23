// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/go-logr/logr"
	appsv1 "k8s.io/api/apps/v1"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	k8sErrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	pluginv2contract "github.com/mattermost/mattermost/server/public/pluginv2/contract"

	mmv1beta "github.com/mattermost/mattermost-operator/apis/mattermost/v1beta1"
	mmv2alpha1 "github.com/mattermost/mattermost-operator/apis/mattermost/v2alpha1"
	pluginres "github.com/mattermost/mattermost-operator/pkg/plugin"
	plugintls "github.com/mattermost/mattermost-operator/pkg/plugin/tls"
)

const (
	ConditionReady                      = "Ready"
	ConditionVersionSkew                = "VersionSkew"
	ConditionApprovalRequired           = "ApprovalRequired"
	ConditionPrivilegedApprovalRequired = "PrivilegedApprovalRequired"
	ConditionPreflightFailed            = "PreflightFailed"
	ConditionRotationStalled            = "RotationStalled"
	ConditionTLSReady                   = "TLSReady"
	ConditionDBReady                    = "DatabaseReady"
	ConditionPluginV2Enabled            = "PluginV2Enabled"

	defaultMaxConcurrentReconciles = 8
	requeueNotReady                = 10 * time.Second
)

// MattermostPluginReconciler reconciles a MattermostPlugin object.
type MattermostPluginReconciler struct {
	client.Client
	Log                     logr.Logger
	Scheme                  *runtime.Scheme
	Clock                   func() time.Time
	DefaultLoaderImage      string
	DefaultRunnerImage      string
	MaxConcurrentReconciles int
}

// NewMattermostPluginReconciler creates a MattermostPluginReconciler wired to the manager.
func NewMattermostPluginReconciler(mgr ctrl.Manager) *MattermostPluginReconciler {
	return &MattermostPluginReconciler{
		Client:                  mgr.GetClient(),
		Log:                     ctrl.Log.WithName("controllers").WithName("MattermostPlugin"),
		Scheme:                  mgr.GetScheme(),
		Clock:                   time.Now,
		DefaultLoaderImage:      mmv2alpha1.DefaultLoaderImage,
		DefaultRunnerImage:      mmv2alpha1.DefaultRunnerImage,
		MaxConcurrentReconciles: defaultMaxConcurrentReconciles,
	}
}

func (r *MattermostPluginReconciler) now() time.Time {
	if r.Clock != nil {
		return r.Clock().UTC()
	}
	return time.Now().UTC()
}

// CRDInstalled reports whether the cluster has the MattermostPlugin CRD. A controller for a kind
// that the cluster does not know stops the whole manager.
func CRDInstalled(mapper meta.RESTMapper) (bool, error) {
	_, err := mapper.RESTMapping(mmv2alpha1.GroupVersion.WithKind("MattermostPlugin").GroupKind(), mmv2alpha1.GroupVersion.Version)
	if meta.IsNoMatchError(err) {
		return false, nil
	}
	return err == nil, err
}

// SetupWithManager registers the MattermostPlugin controller with the manager.
func (r *MattermostPluginReconciler) SetupWithManager(mgr ctrl.Manager) error {
	concurrency := r.MaxConcurrentReconciles
	if concurrency <= 0 {
		concurrency = defaultMaxConcurrentReconciles
	}
	return ctrl.NewControllerManagedBy(mgr).
		For(&mmv2alpha1.MattermostPlugin{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&corev1.Secret{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Owns(&policyv1.PodDisruptionBudget{}).
		Owns(&autoscalingv2.HorizontalPodAutoscaler{}).
		Owns(&batchv1.Job{}).
		WithOptions(controller.Options{MaxConcurrentReconciles: concurrency}).
		Complete(r)
}

// Reconcile drives cluster state toward the desired MattermostPlugin spec.
func (r *MattermostPluginReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	reqLogger := r.Log.WithValues("namespace", req.Namespace, "name", req.Name)

	p := &mmv2alpha1.MattermostPlugin{}
	if err := r.Get(ctx, req.NamespacedName, p); err != nil {
		if k8sErrors.IsNotFound(err) {
			return ctrl.Result{}, r.refreshRegistries(ctx, req.Namespace)
		}
		return ctrl.Result{}, err
	}
	defer recordPluginMetrics(p)

	mm := &mmv1beta.Mattermost{}
	if err := r.Get(ctx, types.NamespacedName{Name: p.Spec.MattermostRef.Name, Namespace: p.Namespace}, mm); err != nil {
		if k8sErrors.IsNotFound(err) {
			r.setCondition(p, ConditionReady, metav1.ConditionFalse, "MattermostNotFound",
				fmt.Sprintf("Parent Mattermost %q not found", p.Spec.MattermostRef.Name))
			p.Status.State = mmv2alpha1.PluginStateFailed
			p.Status.ObservedGeneration = p.Generation
			_ = r.Status().Update(ctx, p)
			return ctrl.Result{RequeueAfter: requeueNotReady}, nil
		}
		return ctrl.Result{}, err
	}

	p.Status.ObservedGeneration = p.Generation
	p.Status.DNSSlug = mmv2alpha1.DNSSlug(p.Spec.PluginID)
	p.Status.PGSlug = mmv2alpha1.PGSlug(p.Spec.PluginID)
	p.Status.ServiceName = mmv2alpha1.ResourceName(p.Spec.PluginID)
	p.Status.SAN = mmv2alpha1.PluginSAN(p.Spec.PluginID, p.Namespace)

	if mm.PluginV2Enabled() {
		r.setCondition(p, ConditionPluginV2Enabled, metav1.ConditionTrue, "Enabled", "Plugin v2 is turned on for the Mattermost installation")
	} else {
		r.setCondition(p, ConditionPluginV2Enabled, metav1.ConditionFalse, "Disabled",
			fmt.Sprintf("Set spec.pluginV2.enabled=true on Mattermost %q; until then the plugin cannot connect to it", mm.Name))
	}

	// A missing approval stops the plugin. The other gates below leave existing replicas running.
	approvalReason, approvalMessage := pluginres.MissingApproval(p)
	if approvalReason == pluginres.ReasonPrivilegedApprovalRequired {
		r.setCondition(p, ConditionPrivilegedApprovalRequired, metav1.ConditionTrue, approvalReason, approvalMessage)
	} else {
		r.setCondition(p, ConditionPrivilegedApprovalRequired, metav1.ConditionFalse, "PrivilegedApprovedOrNotRequired", "Privileged approval satisfied or not required")
	}
	if approvalReason != "" {
		reqLogger.Info("Stopping plugin that is not approved", "pluginID", p.Spec.PluginID, "reason", approvalReason, "message", approvalMessage)
		r.setCondition(p, ConditionApprovalRequired, metav1.ConditionTrue, approvalReason, approvalMessage)
		if err := r.stopPlugin(ctx, p); err != nil {
			return ctrl.Result{}, fmt.Errorf("stop plugin that is not approved: %w", err)
		}
		if err := r.reconcileRegistryConfigMap(ctx, mm); err != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile registry ConfigMap: %w", err)
		}
	} else {
		r.setCondition(p, ConditionApprovalRequired, metav1.ConditionFalse, "Approved", "Required capabilities and permissions hash acknowledged")
	}

	if reason := checkVersionSkew(p, mm); reason != "" {
		reqLogger.Info("Rejecting Mode 2 plugin-runner rollout due to version skew", "reason", reason)
		return r.blockRollout(ctx, p, mmv2alpha1.PluginStateSkewRejected, "VersionSkewDetected", reason, ConditionVersionSkew)
	}
	r.setCondition(p, ConditionVersionSkew, metav1.ConditionFalse, "VersionCompatible", "Runner matches Core version")

	if err := pluginres.ValidateDigestPinned(p); err != nil {
		reqLogger.Info("Rejecting plugin rollout due to unpinned Mode 4 image", "reason", err.Error())
		return r.blockRollout(ctx, p, mmv2alpha1.PluginStateFailed, "UnpinnedImage", err.Error(), ConditionPreflightFailed)
	}
	if err := pluginres.ValidateDatabaseAccess(p); err != nil {
		reqLogger.Info("Rejecting plugin rollout due to unsupported database access", "reason", err.Error())
		return r.blockRollout(ctx, p, mmv2alpha1.PluginStateFailed, "UnsupportedDatabaseAccess", err.Error(), ConditionPreflightFailed)
	}
	if err := pluginres.ValidateDatabaseBudget(p); err != nil {
		reqLogger.Info("Rejecting plugin rollout due to DB budget preflight failure", "reason", err.Error())
		return r.blockRollout(ctx, p, mmv2alpha1.PluginStateFailed, "InvalidDatabaseBudget", err.Error(), ConditionPreflightFailed)
	}
	if err := pluginres.ValidateClosedGuardReplicas(p); err != nil {
		reqLogger.Info("Rejecting closed-guard Mode 4 rollout with fewer than 2 replicas", "reason", err.Error())
		return r.blockRollout(ctx, p, mmv2alpha1.PluginStateFailed, "ClosedGuardMinReplicas", err.Error(), ConditionPreflightFailed)
	}
	r.setCondition(p, ConditionPreflightFailed, metav1.ConditionFalse, "PreflightPassed", "Preflight checks passed")

	if approvalReason != "" {
		return r.blockRollout(ctx, p, mmv2alpha1.PluginStateApprovalRequired, approvalReason, approvalMessage)
	}

	if err := r.reconcileRegistryConfigMap(ctx, mm); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile registry ConfigMap: %w", err)
	}

	if p.EffectivePlacement() == mmv2alpha1.PluginPlacementInProcess {
		if err := r.cleanupRemoteResources(ctx, p); err != nil {
			return ctrl.Result{}, err
		}
		p.Status.State = mmv2alpha1.PluginStateReady
		p.Status.Replicas = 0
		p.Status.ReadyReplicas = 0
		r.setCondition(p, ConditionReady, metav1.ConditionTrue, "InProcessPlacement", "Plugin configured for in-process Core execution")
		return ctrl.Result{}, r.Status().Update(ctx, p)
	}

	caBundle, err := r.reconcileCoreGateway(ctx, mm)
	if errors.Is(err, errGatewayInUse) {
		r.setCondition(p, ConditionReady, metav1.ConditionFalse, "CoreGatewayInUse", err.Error())
		p.Status.State = mmv2alpha1.PluginStateFailed
		_ = r.Status().Update(ctx, p)
	}
	if err != nil {
		return ctrl.Result{}, err
	}

	tlsSecretName, tlsStatus, err := r.reconcilePluginTLS(ctx, p, caBundle)
	if err != nil {
		r.setCondition(p, ConditionTLSReady, metav1.ConditionFalse, "TLSError", err.Error())
		p.Status.State = mmv2alpha1.PluginStateFailed
		_ = r.Status().Update(ctx, p)
		return ctrl.Result{}, fmt.Errorf("reconcile plugin TLS: %w", err)
	}
	p.Status.TLS = tlsStatus
	r.setCondition(p, ConditionTLSReady, metav1.ConditionTrue, "TLSReady", "mTLS certificate secret is valid")

	dbSecretName, dbStatus, err := r.reconcileDatabase(ctx, p)
	if err != nil {
		r.setCondition(p, ConditionDBReady, metav1.ConditionFalse, "DBError", err.Error())
		p.Status.State = mmv2alpha1.PluginStateFailed
		_ = r.Status().Update(ctx, p)
		return ctrl.Result{}, fmt.Errorf("reconcile database: %w", err)
	}
	p.Status.Database = dbStatus
	r.setCondition(p, ConditionDBReady, metav1.ConditionTrue, "DBReady", "Database configuration reconciled")

	if err = r.reconcileServiceAccount(ctx, p); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile ServiceAccount: %w", err)
	}

	if err = r.reconcileNetworkPolicy(ctx, p); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile NetworkPolicy: %w", err)
	}
	if ciliumPol := pluginres.BuildCiliumFQDNPolicy(p); ciliumPol != nil {
		if err = r.reconcileUnstructured(ctx, p, ciliumPol); err != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile CiliumNetworkPolicy: %w", err)
		}
	}
	if stJob := pluginres.BuildNetworkPolicySelfTestJob(p); stJob != nil {
		if err = r.ensureJobExists(ctx, p, stJob); err != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile NetworkPolicy self-test Job: %w", err)
		}
		p.Status.SelfTestJobName = stJob.Name
	}

	if err = r.reconcileHeadlessService(ctx, p); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile headless Service: %w", err)
	}

	// The OnInstall Job must succeed before the Deployment rolls.
	installJob := pluginres.BuildOnInstallJob(p, tlsSecretName, dbSecretName, r.DefaultLoaderImage, r.DefaultRunnerImage)
	if previous := p.Status.OnInstallJobName; previous != "" && (installJob == nil || installJob.Name != previous) {
		if err = r.expireOnInstallJob(ctx, types.NamespacedName{Name: previous, Namespace: p.Namespace}); err != nil {
			return ctrl.Result{}, fmt.Errorf("expire previous OnInstall Job: %w", err)
		}
	}
	if installJob != nil {
		installed, installErr := r.reconcileOnInstallJob(ctx, p, installJob)
		if installErr != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile OnInstall Job: %w", installErr)
		}
		if !installed {
			p.Status.State = mmv2alpha1.PluginStateReconciling
			r.setCondition(p, ConditionReady, metav1.ConditionFalse, "OnInstallRunning",
				fmt.Sprintf("Waiting for cluster-once OnInstall Job %q to complete", installJob.Name))
			if err = r.Status().Update(ctx, p); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: requeueNotReady}, nil
		}
	}

	dep, err := r.reconcileDeployment(ctx, p, tlsSecretName, dbSecretName)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile Deployment: %w", err)
	}

	if err = r.reconcilePDB(ctx, p); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile PDB: %w", err)
	}

	if err := r.reconcileHPA(ctx, p); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile HPA: %w", err)
	}

	desired := p.EffectiveReplicas()
	p.Status.Replicas = dep.Status.Replicas
	p.Status.ReadyReplicas = dep.Status.ReadyReplicas
	p.Status.Cutover = pluginres.EvaluateCutover(p, dep.Status.ReadyReplicas)

	result := ctrl.Result{}
	if dep.Status.ReadyReplicas >= desired && dep.Status.UpdatedReplicas >= desired {
		p.Status.State = mmv2alpha1.PluginStateReady
		r.setCondition(p, ConditionReady, metav1.ConditionTrue, "AllReplicasReady",
			fmt.Sprintf("%d/%d plugin replicas ready", dep.Status.ReadyReplicas, desired))
	} else {
		p.Status.State = mmv2alpha1.PluginStateReconciling
		r.setCondition(p, ConditionReady, metav1.ConditionFalse, "ReplicasNotReady",
			fmt.Sprintf("%d/%d plugin replicas ready", dep.Status.ReadyReplicas, desired))
		result.RequeueAfter = requeueNotReady
	}
	if err := r.Status().Update(ctx, p); err != nil {
		return ctrl.Result{}, err
	}
	// Render the registry again so it picks up the new cutover status.
	if err := r.reconcileRegistryConfigMap(ctx, mm); err != nil {
		return ctrl.Result{}, fmt.Errorf("sync registry ConfigMap after status update: %w", err)
	}
	return result, nil
}

// blockRollout sets the given conditions plus Ready=False and persists the status.
func (r *MattermostPluginReconciler) blockRollout(ctx context.Context, p *mmv2alpha1.MattermostPlugin, state mmv2alpha1.PluginState, reason, msg string, conditions ...string) (ctrl.Result, error) {
	p.Status.State = state
	for _, condType := range conditions {
		r.setCondition(p, condType, metav1.ConditionTrue, reason, msg)
	}
	r.setCondition(p, ConditionReady, metav1.ConditionFalse, reason, msg)
	return ctrl.Result{}, r.Status().Update(ctx, p)
}

// stopPlugin deletes everything that runs the plugin's code. The NetworkPolicy stays, because the
// pods need time to terminate.
func (r *MattermostPluginReconciler) stopPlugin(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	key := types.NamespacedName{Name: mmv2alpha1.ResourceName(p.Spec.PluginID), Namespace: p.Namespace}
	if err := r.deleteIfOwned(ctx, p, key, &appsv1.Deployment{}); client.IgnoreNotFound(err) != nil {
		return err
	}
	p.Status.Replicas = 0
	p.Status.ReadyReplicas = 0

	// A finished Job stays, so that it does not run again after a new approval.
	if job := p.Status.OnInstallJobName; job != "" && !r.isJobSucceeded(ctx, p.Namespace, job) {
		return client.IgnoreNotFound(r.deleteIfOwned(ctx, p, types.NamespacedName{Name: job, Namespace: p.Namespace}, &batchv1.Job{}))
	}
	return nil
}

func checkVersionSkew(p *mmv2alpha1.MattermostPlugin, mm *mmv1beta.Mattermost) string {
	if p.EffectiveRuntime() != mmv2alpha1.PluginRuntimeRunner {
		return ""
	}
	if want, core := p.Spec.ServerVersionSHA, mm.Annotations[mmv2alpha1.AnnotationServerSHA]; want != "" && core != "" && core != want {
		return fmt.Sprintf("plugin-runner serverVersionSHA %q does not match Mattermost %s %q",
			want, mmv2alpha1.AnnotationServerSHA, core)
	}
	if want, core := p.Spec.BridgeSchemaVersion, mm.Annotations[mmv2alpha1.AnnotationBridgeSchemaVersion]; want != "" && core != "" && core != want {
		return fmt.Sprintf("plugin-runner bridgeSchemaVersion %q does not match Mattermost %s %q",
			want, mmv2alpha1.AnnotationBridgeSchemaVersion, core)
	}
	return ""
}

func (r *MattermostPluginReconciler) setCondition(p *mmv2alpha1.MattermostPlugin, condType string, status metav1.ConditionStatus, reason, msg string) {
	meta.SetStatusCondition(&p.Status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             status,
		ObservedGeneration: p.Generation,
		Reason:             reason,
		Message:            msg,
	})
}

func (r *MattermostPluginReconciler) createOwned(ctx context.Context, owner metav1.Object, obj client.Object) error {
	if err := controllerutil.SetControllerReference(owner, obj, r.Scheme); err != nil {
		return err
	}
	return r.Create(ctx, obj)
}

// apply creates desired if it is missing. Otherwise merge copies the managed fields from
// desired onto the live object in existing, which is then updated.
func (r *MattermostPluginReconciler) apply(ctx context.Context, owner metav1.Object, desired, existing client.Object, merge func()) error {
	err := r.Get(ctx, client.ObjectKeyFromObject(desired), existing)
	if k8sErrors.IsNotFound(err) {
		return r.createOwned(ctx, owner, desired)
	}
	if err != nil {
		return err
	}
	merge()
	return r.Update(ctx, existing)
}

// deleteIfOwned deletes the object at key only if this plugin controls it.
func (r *MattermostPluginReconciler) deleteIfOwned(ctx context.Context, p *mmv2alpha1.MattermostPlugin, key types.NamespacedName, obj client.Object) error {
	if err := r.Get(ctx, key, obj); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(obj, p) {
		return nil
	}
	// The API's default for a Job leaves its pods running.
	return r.Delete(ctx, obj, client.PropagationPolicy(metav1.DeletePropagationBackground))
}

// ensureLeafSecret keeps a current leaf certificate for san in the TLS Secret at key
// and returns the certificate's expiry.
func (r *MattermostPluginReconciler) ensureLeafSecret(ctx context.Context, owner metav1.Object, key types.NamespacedName, labels map[string]string, ca *plugintls.CABundle, san string, rotateBefore time.Duration) (time.Time, error) {
	now := r.now()
	secret := &corev1.Secret{}
	err := r.Get(ctx, key, secret)
	if err != nil && !k8sErrors.IsNotFound(err) {
		return time.Time{}, err
	}
	exists := err == nil
	if exists {
		if renew, cert := plugintls.NeedsRenewal(secret.Data, ca, san, now, rotateBefore); !renew {
			return cert.NotAfter, nil
		}
	}

	leaf, err := plugintls.MintLeaf(ca, san, now, plugintls.DefaultLeafValidity)
	if err != nil {
		return time.Time{}, err
	}
	if exists {
		secret.Data = leaf.SecretData()
		return leaf.NotAfter, r.Update(ctx, secret)
	}
	secret = &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      key.Name,
			Namespace: key.Namespace,
			Labels:    labels,
		},
		Type: corev1.SecretTypeTLS,
		Data: leaf.SecretData(),
	}
	return leaf.NotAfter, r.createOwned(ctx, owner, secret)
}

func (r *MattermostPluginReconciler) reconcilePluginTLS(ctx context.Context, p *mmv2alpha1.MattermostPlugin, ca *plugintls.CABundle) (string, *mmv2alpha1.PluginTLSStatus, error) {
	mode := cmp.Or(p.Spec.TLS.Mode, mmv2alpha1.PluginTLSModeOperatorCA)

	if mode == mmv2alpha1.PluginTLSModeExistingSecret {
		if p.Spec.TLS.ExistingSecret == "" {
			return "", nil, fmt.Errorf("tls.existingSecret is required when tls.mode is existing-secret")
		}
		return p.Spec.TLS.ExistingSecret, &mmv2alpha1.PluginTLSStatus{
			SecretName: p.Spec.TLS.ExistingSecret,
		}, nil
	}

	secretName := mmv2alpha1.TLSSecretName(p.Spec.PluginID)
	if mode == mmv2alpha1.PluginTLSModeCertManager {
		desiredCert, err := plugintls.BuildCertManagerCertificate(p)
		if err != nil {
			return "", nil, err
		}
		if err := r.reconcileUnstructured(ctx, p, desiredCert); err != nil {
			return "", nil, err
		}
		return secretName, &mmv2alpha1.PluginTLSStatus{
			SecretName: secretName,
		}, nil
	}

	rotateBefore := plugintls.DefaultRotateBefore
	if p.Spec.TLS.RotateBeforeDays > 0 {
		rotateBefore = time.Duration(p.Spec.TLS.RotateBeforeDays) * 24 * time.Hour
	}
	key := types.NamespacedName{Name: secretName, Namespace: p.Namespace}
	expiry, err := r.ensureLeafSecret(ctx, p, key, pluginres.ResourceLabels(p), ca,
		mmv2alpha1.PluginSAN(p.Spec.PluginID, p.Namespace), rotateBefore)
	if err != nil {
		return "", nil, err
	}
	notAfter := metav1.NewTime(expiry)
	return secretName, &mmv2alpha1.PluginTLSStatus{
		ActiveCAGeneration: ca.Generation,
		LeafNotAfter:       &notAfter,
		DualRootActive:     ca.DualRootActive(),
		SecretName:         secretName,
	}, nil
}

func (r *MattermostPluginReconciler) reconcileDatabase(ctx context.Context, p *mmv2alpha1.MattermostPlugin) (string, *mmv2alpha1.PluginDatabaseStatus, error) {
	if !p.RequiresDatabase() {
		return "", &mmv2alpha1.PluginDatabaseStatus{
			RotationState: mmv2alpha1.RotationStateIdle,
		}, nil
	}

	isolation := string(pluginv2contract.IsolationForDatabaseAccess(string(p.DatabaseAccess())))

	if p.Spec.Database.ExistingSecret != "" {
		return p.Spec.Database.ExistingSecret, &mmv2alpha1.PluginDatabaseStatus{
			RotationState:  mmv2alpha1.RotationStateIdle,
			SecretName:     p.Spec.Database.ExistingSecret,
			IsolationLevel: isolation,
		}, nil
	}
	if p.Spec.Database.ExternalDsnSecret != "" {
		return p.Spec.Database.ExternalDsnSecret, &mmv2alpha1.PluginDatabaseStatus{
			RotationState:  mmv2alpha1.RotationStateIdle,
			SecretName:     p.Spec.Database.ExternalDsnSecret,
			IsolationLevel: "external-unverified",
		}, nil
	}

	dbSecretName := mmv2alpha1.DBSecretName(p.Spec.PluginID)
	status := mmv2alpha1.PluginDatabaseStatus{
		RotationState:  mmv2alpha1.RotationStateIdle,
		ActiveSlot:     "a",
		DSNGeneration:  1,
		SecretName:     dbSecretName,
		IsolationLevel: isolation,
	}
	if p.Status.Database != nil && p.Status.Database.DSNGeneration > 0 {
		status = *p.Status.Database.DeepCopy()
		status.SecretName = dbSecretName
		status.IsolationLevel = isolation
	}

	if pluginres.NeedsProvisionerJob(p) {
		provisioned, err := r.ensureProvisioned(ctx, p, &status)
		if err != nil {
			return "", nil, err
		}
		if !provisioned {
			return dbSecretName, &status, nil
		}

		rotateSucceeded := status.RotationState == mmv2alpha1.RotationStateOverlapping &&
			r.isJobSucceeded(ctx, p.Namespace, status.ProvisionerJobName)
		disableSucceeded := status.RotationState == mmv2alpha1.RotationStateConverged && status.DisableJobName != "" &&
			r.isJobSucceeded(ctx, p.Namespace, status.DisableJobName)
		replicasConverged := p.Status.ReadyReplicas >= p.EffectiveReplicas() && p.Status.ReadyReplicas > 0

		decision := pluginres.EvaluateRotation(p, status, rotateSucceeded, disableSucceeded, replicasConverged, r.now())
		status = decision.NextStatus

		if decision.Stalled {
			r.setCondition(p, ConditionRotationStalled, metav1.ConditionTrue, "GraceWindowExceeded", decision.StallMsg)
		} else {
			r.setCondition(p, ConditionRotationStalled, metav1.ConditionFalse, "RotationHealthy", "No rotation stall")
		}

		if decision.JobAction != "" {
			actionJob := pluginres.BuildProvisionerActionJob(p, decision.JobGen, decision.JobAction, decision.JobSlot)
			if err := r.ensureJobExists(ctx, p, actionJob); err != nil {
				return "", nil, err
			}
			if decision.JobAction == pluginres.ProvisionerActionRotate {
				status.ProvisionerJobName = actionJob.Name
			} else if decision.JobAction == pluginres.ProvisionerActionDisable {
				status.DisableJobName = actionJob.Name
			}
		}
	}

	return dbSecretName, &status, nil
}

// ensureProvisioned runs the ensure Job when the plugin's runtime or database access is not the
// one its roles were provisioned for, and reports whether they are up to date. The Job sets a new
// password on the active slot, so it never runs again without need or during a rotation.
func (r *MattermostPluginReconciler) ensureProvisioned(ctx context.Context, p *mmv2alpha1.MattermostPlugin, status *mmv2alpha1.PluginDatabaseStatus) (bool, error) {
	want := pluginres.ProvisionedFor(p)
	rotating := status.RotationState == mmv2alpha1.RotationStateOverlapping || status.RotationState == mmv2alpha1.RotationStateConverged
	if status.ProvisionedFor == want || rotating {
		return true, nil
	}
	status.ProvisionedFor = ""

	job := pluginres.BuildProvisionerJob(p, 1, status.ActiveSlot)
	status.ProvisionerJobName = job.Name
	existing := &batchv1.Job{}
	err := r.Get(ctx, client.ObjectKeyFromObject(job), existing)
	if k8sErrors.IsNotFound(err) {
		return false, r.createOwned(ctx, p, job)
	}
	if err != nil {
		return false, err
	}
	if existing.Annotations[pluginres.AnnotationProvisionedFor] != want {
		// The deletion event triggers the reconcile that creates the new Job.
		err = r.Delete(ctx, existing, client.PropagationPolicy(metav1.DeletePropagationForeground))
		return false, client.IgnoreNotFound(err)
	}
	if existing.Status.Succeeded == 0 {
		return false, nil
	}
	status.ProvisionedFor = want
	return true, nil
}

func (r *MattermostPluginReconciler) ensureJobExists(ctx context.Context, p *mmv2alpha1.MattermostPlugin, job *batchv1.Job) error {
	existing := &batchv1.Job{}
	err := r.Get(ctx, types.NamespacedName{Name: job.Name, Namespace: job.Namespace}, existing)
	if k8sErrors.IsNotFound(err) {
		return r.createOwned(ctx, p, job)
	}
	return err
}

// reconcileOnInstallJob runs the OnInstall Job unless it already succeeded, and reports whether it
// did. The result is saved in the status before the Job may expire.
func (r *MattermostPluginReconciler) reconcileOnInstallJob(ctx context.Context, p *mmv2alpha1.MattermostPlugin, job *batchv1.Job) (bool, error) {
	p.Status.OnInstallJobName = job.Name

	existing := &batchv1.Job{}
	err := r.Get(ctx, client.ObjectKeyFromObject(job), existing)
	if k8sErrors.IsNotFound(err) {
		if p.Status.OnInstallCompletedJobName == job.Name {
			return true, nil
		}
		return false, r.createOwned(ctx, p, job)
	}
	if err != nil {
		return false, err
	}

	succeeded := existing.Status.Succeeded > 0
	if succeeded && p.Status.OnInstallCompletedJobName != job.Name {
		p.Status.OnInstallCompletedJobName = job.Name
		if err = r.Status().Update(ctx, p); err != nil {
			return false, err
		}
	}
	failed := slices.ContainsFunc(existing.Status.Conditions, func(c batchv1.JobCondition) bool {
		return c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue
	})
	if succeeded || failed {
		if err = r.expireOnInstallJob(ctx, client.ObjectKeyFromObject(job)); err != nil {
			return false, err
		}
	}
	return p.Status.OnInstallCompletedJobName == job.Name, nil
}

func (r *MattermostPluginReconciler) expireOnInstallJob(ctx context.Context, key types.NamespacedName) error {
	job := &batchv1.Job{}
	if err := r.Get(ctx, key, job); err != nil {
		return client.IgnoreNotFound(err)
	}
	if job.Spec.TTLSecondsAfterFinished != nil {
		return nil
	}
	ttl := pluginres.OnInstallJobTTLSeconds
	job.Spec.TTLSecondsAfterFinished = &ttl
	return client.IgnoreNotFound(r.Update(ctx, job))
}

func (r *MattermostPluginReconciler) isJobSucceeded(ctx context.Context, namespace, name string) bool {
	job := &batchv1.Job{}
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, job); err != nil {
		return false
	}
	return job.Status.Succeeded > 0
}

func (r *MattermostPluginReconciler) reconcileUnstructured(ctx context.Context, owner metav1.Object, desired *unstructured.Unstructured) error {
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(desired.GroupVersionKind())
	err := r.Get(ctx, types.NamespacedName{Name: desired.GetName(), Namespace: desired.GetNamespace()}, existing)
	if k8sErrors.IsNotFound(err) {
		return r.createOwned(ctx, owner, desired)
	}
	if err != nil {
		return err
	}
	desired.SetResourceVersion(existing.GetResourceVersion())
	if refErr := controllerutil.SetControllerReference(owner, desired, r.Scheme); refErr != nil {
		return refErr
	}
	return r.Update(ctx, desired)
}

func (r *MattermostPluginReconciler) reconcileServiceAccount(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	desired := pluginres.BuildServiceAccount(p)
	existing := &corev1.ServiceAccount{}
	return r.apply(ctx, p, desired, existing, func() {
		existing.AutomountServiceAccountToken = desired.AutomountServiceAccountToken
		existing.Labels = desired.Labels
	})
}

func (r *MattermostPluginReconciler) reconcileNetworkPolicy(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	existing := &networkingv1.NetworkPolicy{}
	desired := pluginres.BuildNetworkPolicy(p)
	if desired == nil {
		key := types.NamespacedName{Name: mmv2alpha1.ResourceName(p.Spec.PluginID), Namespace: p.Namespace}
		return r.deleteIfOwned(ctx, p, key, existing)
	}
	return r.apply(ctx, p, desired, existing, func() {
		existing.Spec = desired.Spec
		existing.Labels = desired.Labels
	})
}

func (r *MattermostPluginReconciler) reconcileHeadlessService(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	desired := pluginres.BuildHeadlessService(p)
	existing := &corev1.Service{}
	return r.apply(ctx, p, desired, existing, func() {
		existing.Spec.Selector = desired.Spec.Selector
		existing.Spec.Ports = desired.Spec.Ports
		existing.Spec.PublishNotReadyAddresses = desired.Spec.PublishNotReadyAddresses
		existing.Labels = desired.Labels
	})
}

func (r *MattermostPluginReconciler) reconcileDeployment(ctx context.Context, p *mmv2alpha1.MattermostPlugin, tlsSecretName, dbSecretName string) (*appsv1.Deployment, error) {
	desired := pluginres.BuildDeploymentWithImages(p, tlsSecretName, dbSecretName, r.DefaultLoaderImage, r.DefaultRunnerImage)
	existing := &appsv1.Deployment{}
	err := r.Get(ctx, types.NamespacedName{Name: desired.Name, Namespace: desired.Namespace}, existing)
	if k8sErrors.IsNotFound(err) {
		if createErr := r.createOwned(ctx, p, desired); createErr != nil {
			return nil, createErr
		}
		return desired, nil
	}
	if err != nil {
		return nil, err
	}
	// Keep the live replica count so the reconciler never fights the HPA.
	if p.Spec.Autoscaling != nil && p.Spec.Autoscaling.Enabled && existing.Spec.Replicas != nil {
		desired.Spec.Replicas = existing.Spec.Replicas
	}
	// Keep annotations set by others, such as `kubectl rollout restart`.
	annotations := maps.Clone(existing.Spec.Template.Annotations)
	if len(annotations) > 0 {
		maps.Copy(annotations, desired.Spec.Template.Annotations)
		desired.Spec.Template.Annotations = annotations
	}
	existing.Spec = desired.Spec
	existing.Labels = desired.Labels
	if err := r.Update(ctx, existing); err != nil {
		return nil, err
	}
	return existing, nil
}

func (r *MattermostPluginReconciler) reconcileHPA(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	existing := &autoscalingv2.HorizontalPodAutoscaler{}
	desired := pluginres.BuildHPA(p)
	if desired == nil {
		key := types.NamespacedName{Name: mmv2alpha1.ResourceName(p.Spec.PluginID), Namespace: p.Namespace}
		return r.deleteIfOwned(ctx, p, key, existing)
	}
	return r.apply(ctx, p, desired, existing, func() {
		existing.Spec = desired.Spec
		existing.Labels = desired.Labels
	})
}

func (r *MattermostPluginReconciler) reconcilePDB(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	existing := &policyv1.PodDisruptionBudget{}
	desired := pluginres.BuildPodDisruptionBudget(p)
	if desired == nil {
		key := types.NamespacedName{Name: mmv2alpha1.ResourceName(p.Spec.PluginID), Namespace: p.Namespace}
		return r.deleteIfOwned(ctx, p, key, existing)
	}
	return r.apply(ctx, p, desired, existing, func() {
		existing.Spec = desired.Spec
		existing.Labels = desired.Labels
	})
}

func (r *MattermostPluginReconciler) cleanupRemoteResources(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	key := types.NamespacedName{Name: resName, Namespace: p.Namespace}

	for _, obj := range []client.Object{
		&appsv1.Deployment{},
		&policyv1.PodDisruptionBudget{},
		&autoscalingv2.HorizontalPodAutoscaler{},
		&networkingv1.NetworkPolicy{},
		&corev1.Service{},
	} {
		if err := r.deleteIfOwned(ctx, p, key, obj); client.IgnoreNotFound(err) != nil {
			return err
		}
	}
	return nil
}
