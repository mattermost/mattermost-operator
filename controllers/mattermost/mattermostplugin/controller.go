// Copyright (c) 2017-present Mattermost, Inc. All Rights Reserved.
// See License.txt for license information.

package mattermostplugin

import (
	"context"
	"fmt"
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
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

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
	ConditionSharedRoleWarn             = "SharedRoleWarning"
	ConditionRotationStalled            = "RotationStalled"
	ConditionTLSReady                   = "TLSReady"
	ConditionDBReady                    = "DatabaseReady"

	requeueNotReady = 10 * time.Second
)

// MattermostPluginReconciler reconciles a MattermostPlugin object.
type MattermostPluginReconciler struct {
	client.Client
	Log                logr.Logger
	Scheme             *runtime.Scheme
	Clock              func() time.Time
	DefaultLoaderImage string
	DefaultRunnerImage string
}

// NewMattermostPluginReconciler creates a MattermostPluginReconciler wired to the manager.
func NewMattermostPluginReconciler(mgr ctrl.Manager) *MattermostPluginReconciler {
	return &MattermostPluginReconciler{
		Client:             mgr.GetClient(),
		Log:                ctrl.Log.WithName("controllers").WithName("MattermostPlugin"),
		Scheme:             mgr.GetScheme(),
		Clock:              time.Now,
		DefaultLoaderImage: mmv2alpha1.DefaultLoaderImage,
		DefaultRunnerImage: mmv2alpha1.DefaultRunnerImage,
	}
}

func (r *MattermostPluginReconciler) now() time.Time {
	if r.Clock != nil {
		return r.Clock().UTC()
	}
	return time.Now().UTC()
}

// SetupWithManager registers the MattermostPlugin controller with the manager.
func (r *MattermostPluginReconciler) SetupWithManager(mgr ctrl.Manager) error {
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
		Complete(r)
}

// Reconcile drives cluster state toward the desired MattermostPlugin spec.
func (r *MattermostPluginReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	reqLogger := r.Log.WithValues("namespace", req.Namespace, "name", req.Name)

	p := &mmv2alpha1.MattermostPlugin{}
	if err := r.Get(ctx, req.NamespacedName, p); err != nil {
		if k8sErrors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}
	defer func() {
		recordPluginMetrics(p)
	}()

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

	// Populate deterministic identity fields in status.
	p.Status.ObservedGeneration = p.Generation
	p.Status.DNSSlug = mmv2alpha1.DNSSlug(p.Spec.PluginID)
	p.Status.PGSlug = mmv2alpha1.PGSlug(p.Spec.PluginID)
	p.Status.ServiceName = mmv2alpha1.ResourceName(p.Spec.PluginID)
	p.Status.SAN = mmv2alpha1.PluginSAN(p.Spec.PluginID, p.Namespace)

	// Guard against Mode 2 bridge version skew before mutating the Deployment so existing replicas keep serving.
	if skewReason := checkVersionSkew(p, mm); skewReason != "" {
		reqLogger.Info("Rejecting Mode 2 plugin-runner rollout due to version skew", "reason", skewReason)
		p.Status.State = mmv2alpha1.PluginStateSkewRejected
		r.setCondition(p, ConditionVersionSkew, metav1.ConditionTrue, "VersionSkewDetected", skewReason)
		r.setCondition(p, ConditionReady, metav1.ConditionFalse, "VersionSkewDetected", skewReason)
		if err := r.Status().Update(ctx, p); err != nil {
			return ctrl.Result{}, err
		}
		return ctrl.Result{}, nil
	}
	r.setCondition(p, ConditionVersionSkew, metav1.ConditionFalse, "VersionCompatible", "Runner matches Core version")

	// Enforce Mode 4 OCI digest pinning and DB pool-budget preflight before mutating Deployment.
	if err := pluginres.ValidateDigestPinned(p); err != nil {
		reqLogger.Info("Rejecting plugin rollout due to unpinned Mode 4 image", "reason", err.Error())
		p.Status.State = mmv2alpha1.PluginStateFailed
		r.setCondition(p, ConditionPreflightFailed, metav1.ConditionTrue, "UnpinnedImage", err.Error())
		r.setCondition(p, ConditionReady, metav1.ConditionFalse, "UnpinnedImage", err.Error())
		if updateErr := r.Status().Update(ctx, p); updateErr != nil {
			return ctrl.Result{}, updateErr
		}
		return ctrl.Result{}, nil
	}
	if err := pluginres.ValidateDatabaseBudget(p); err != nil {
		reqLogger.Info("Rejecting plugin rollout due to DB budget preflight failure", "reason", err.Error())
		p.Status.State = mmv2alpha1.PluginStateFailed
		r.setCondition(p, ConditionPreflightFailed, metav1.ConditionTrue, "InvalidDatabaseBudget", err.Error())
		r.setCondition(p, ConditionReady, metav1.ConditionFalse, "InvalidDatabaseBudget", err.Error())
		if updateErr := r.Status().Update(ctx, p); updateErr != nil {
			return ctrl.Result{}, updateErr
		}
		return ctrl.Result{}, nil
	}
	if err := pluginres.ValidateClosedGuardReplicas(p); err != nil {
		reqLogger.Info("Rejecting closed-guard Mode 4 rollout with fewer than 2 replicas", "reason", err.Error())
		p.Status.State = mmv2alpha1.PluginStateFailed
		r.setCondition(p, ConditionPreflightFailed, metav1.ConditionTrue, "ClosedGuardMinReplicas", err.Error())
		r.setCondition(p, ConditionReady, metav1.ConditionFalse, "ClosedGuardMinReplicas", err.Error())
		if updateErr := r.Status().Update(ctx, p); updateErr != nil {
			return ctrl.Result{}, updateErr
		}
		return ctrl.Result{}, nil
	}
	r.setCondition(p, ConditionPreflightFailed, metav1.ConditionFalse, "PreflightPassed", "Preflight checks passed")

	// Enforce explicit admin approval for privileged DB tier (read/write access to all Core tables).
	if p.EffectiveDatabaseTier() == mmv2alpha1.DatabaseTierPrivileged && !p.Spec.PrivilegedApproved {
		msg := "Plugin requests privileged database tier (can read and write all Core tables); set spec.privilegedApproved=true after explicit admin approval to deploy"
		reqLogger.Info("Blocking privileged plugin rollout pending explicit privilegedApproved acknowledgement", "pluginID", p.Spec.PluginID)
		p.Status.State = mmv2alpha1.PluginStateApprovalRequired
		r.setCondition(p, ConditionPrivilegedApprovalRequired, metav1.ConditionTrue, "PrivilegedApprovalRequired", msg)
		r.setCondition(p, ConditionApprovalRequired, metav1.ConditionTrue, "PrivilegedApprovalRequired", msg)
		r.setCondition(p, ConditionReady, metav1.ConditionFalse, "PrivilegedApprovalRequired", msg)
		if updateErr := r.Status().Update(ctx, p); updateErr != nil {
			return ctrl.Result{}, updateErr
		}
		return ctrl.Result{}, nil
	}
	r.setCondition(p, ConditionPrivilegedApprovalRequired, metav1.ConditionFalse, "PrivilegedApprovedOrNotRequired", "Privileged database approval satisfied or not required")

	// Enforce GitOps approval and Critical capability acknowledgements (leaves existing Deployment running).
	if consentReason := pluginres.ValidateConsent(p); consentReason != "" {
		reqLogger.Info("Blocking plugin rollout pending GitOps approval", "reason", consentReason)
		p.Status.State = mmv2alpha1.PluginStateApprovalRequired
		r.setCondition(p, ConditionApprovalRequired, metav1.ConditionTrue, "ConsentRequired", consentReason)
		r.setCondition(p, ConditionReady, metav1.ConditionFalse, "ConsentRequired", consentReason)
		if updateErr := r.Status().Update(ctx, p); updateErr != nil {
			return ctrl.Result{}, updateErr
		}
		return ctrl.Result{}, nil
	}
	r.setCondition(p, ConditionApprovalRequired, metav1.ConditionFalse, "Approved", "Required capabilities and permissions hash acknowledged")

	// Always keep the installation's registry.yaml ConfigMap in sync.
	if err := r.reconcileRegistryConfigMap(ctx, mm); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile registry ConfigMap: %w", err)
	}

	// If placement is inProcess, remove remote workloads if they exist and mark Ready.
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

	// Ensure Core Gateway headless Service and mTLS CA + Gateway leaf exist for this installation.
	if err := r.reconcileCoreGatewayService(ctx, mm); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile core gateway service: %w", err)
	}
	caBundle, err := r.reconcileCA(ctx, mm)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile plugin CA: %w", err)
	}
	if err := r.reconcileCoreGatewayTLS(ctx, mm, caBundle); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile core gateway TLS: %w", err)
	}

	// Reconcile plugin leaf TLS certificate.
	tlsSecretName, tlsStatus, err := r.reconcilePluginTLS(ctx, p, caBundle)
	if err != nil {
		r.setCondition(p, ConditionTLSReady, metav1.ConditionFalse, "TLSError", err.Error())
		p.Status.State = mmv2alpha1.PluginStateFailed
		_ = r.Status().Update(ctx, p)
		return ctrl.Result{}, fmt.Errorf("reconcile plugin TLS: %w", err)
	}
	p.Status.TLS = tlsStatus
	r.setCondition(p, ConditionTLSReady, metav1.ConditionTrue, "TLSReady", "mTLS certificate secret is valid")

	// Reconcile database secret / Mode 4 Provisioner Job when required.
	dbSecretName, dbStatus, err := r.reconcileDatabase(ctx, p)
	if err != nil {
		r.setCondition(p, ConditionDBReady, metav1.ConditionFalse, "DBError", err.Error())
		p.Status.State = mmv2alpha1.PluginStateFailed
		_ = r.Status().Update(ctx, p)
		return ctrl.Result{}, fmt.Errorf("reconcile database: %w", err)
	}
	p.Status.Database = dbStatus
	r.setCondition(p, ConditionDBReady, metav1.ConditionTrue, "DBReady", "Database configuration reconciled")

	// Reconcile dedicated zero-RBAC ServiceAccount.
	if err := r.reconcileServiceAccount(ctx, p); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile ServiceAccount: %w", err)
	}

	// Reconcile Layer 3 NetworkPolicy, optional Cilium FQDN policy, and optional egress self-test Job.
	if err := r.reconcileNetworkPolicy(ctx, p); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile NetworkPolicy: %w", err)
	}
	if ciliumPol := pluginres.BuildCiliumFQDNPolicy(p); ciliumPol != nil {
		if err := r.reconcileUnstructured(ctx, p, ciliumPol); err != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile CiliumNetworkPolicy: %w", err)
		}
	}
	if stJob := pluginres.BuildNetworkPolicySelfTestJob(p); stJob != nil {
		if err := r.ensureJobExists(ctx, p, stJob); err != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile NetworkPolicy self-test Job: %w", err)
		}
		p.Status.SelfTestJobName = stJob.Name
	}

	// Reconcile headless Service for Core's EndpointSlice watcher.
	if err := r.reconcileHeadlessService(ctx, p); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile headless Service: %w", err)
	}

	// Run cluster-once OnInstall Job before rolling the Deployment when enabled (§4.2).
	if installJob := pluginres.BuildOnInstallJob(p, tlsSecretName, dbSecretName); installJob != nil {
		if err := r.ensureJobExists(ctx, p, installJob); err != nil {
			return ctrl.Result{}, fmt.Errorf("reconcile OnInstall Job: %w", err)
		}
		p.Status.OnInstallJobName = installJob.Name
		if !r.isJobSucceeded(ctx, p.Namespace, installJob.Name) {
			p.Status.State = mmv2alpha1.PluginStateReconciling
			r.setCondition(p, ConditionReady, metav1.ConditionFalse, "OnInstallRunning",
				fmt.Sprintf("Waiting for cluster-once OnInstall Job %q to complete", installJob.Name))
			if err := r.Status().Update(ctx, p); err != nil {
				return ctrl.Result{}, err
			}
			return ctrl.Result{RequeueAfter: requeueNotReady}, nil
		}
	}

	// Reconcile Deployment and read observed replica readiness.
	dep, err := r.reconcileDeployment(ctx, p, tlsSecretName, dbSecretName, dbStatus)
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile Deployment: %w", err)
	}

	// Reconcile conditional PodDisruptionBudget (minAvailable: 1 only when replicas >= 2).
	if err := r.reconcilePDB(ctx, p); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile PDB: %w", err)
	}

	// Reconcile optional autoscaling/v2 HorizontalPodAutoscaler.
	if err := r.reconcileHPA(ctx, p); err != nil {
		return ctrl.Result{}, fmt.Errorf("reconcile HPA: %w", err)
	}

	desired := p.EffectiveReplicas()
	p.Status.Replicas = dep.Status.Replicas
	p.Status.ReadyReplicas = dep.Status.ReadyReplicas
	p.Status.Cutover = pluginres.EvaluateCutover(p, dep.Status.ReadyReplicas)

	if dep.Status.ReadyReplicas >= desired && dep.Status.UpdatedReplicas >= desired {
		p.Status.State = mmv2alpha1.PluginStateReady
		r.setCondition(p, ConditionReady, metav1.ConditionTrue, "AllReplicasReady",
			fmt.Sprintf("%d/%d plugin replicas ready", dep.Status.ReadyReplicas, desired))
		if err := r.Status().Update(ctx, p); err != nil {
			return ctrl.Result{}, err
		}
		if err := r.reconcileRegistryConfigMap(ctx, mm); err != nil {
			return ctrl.Result{}, fmt.Errorf("sync registry ConfigMap after cutover: %w", err)
		}
		return ctrl.Result{}, nil
	}

	p.Status.State = mmv2alpha1.PluginStateReconciling
	r.setCondition(p, ConditionReady, metav1.ConditionFalse, "ReplicasNotReady",
		fmt.Sprintf("%d/%d plugin replicas ready", dep.Status.ReadyReplicas, desired))
	if err := r.Status().Update(ctx, p); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.reconcileRegistryConfigMap(ctx, mm); err != nil {
		return ctrl.Result{}, fmt.Errorf("sync registry ConfigMap during predeploy: %w", err)
	}
	return ctrl.Result{RequeueAfter: requeueNotReady}, nil
}

func checkVersionSkew(p *mmv2alpha1.MattermostPlugin, mm *mmv1beta.Mattermost) string {
	if p.EffectiveRuntime() != mmv2alpha1.PluginRuntimeRunner {
		return ""
	}
	if p.Spec.ServerVersionSHA != "" && mm.Annotations != nil {
		if coreSHA := mm.Annotations[mmv2alpha1.AnnotationServerSHA]; coreSHA != "" && coreSHA != p.Spec.ServerVersionSHA {
			return fmt.Sprintf("plugin-runner serverVersionSHA %q does not match Mattermost %s %q",
				p.Spec.ServerVersionSHA, mmv2alpha1.AnnotationServerSHA, coreSHA)
		}
	}
	if p.Spec.BridgeSchemaVersion != "" && mm.Annotations != nil {
		if coreSchema := mm.Annotations[mmv2alpha1.AnnotationBridgeSchemaVersion]; coreSchema != "" && coreSchema != p.Spec.BridgeSchemaVersion {
			return fmt.Sprintf("plugin-runner bridgeSchemaVersion %q does not match Mattermost %s %q",
				p.Spec.BridgeSchemaVersion, mmv2alpha1.AnnotationBridgeSchemaVersion, coreSchema)
		}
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
	if err := controllerutil.SetControllerReference(mm, secret, r.Scheme); err != nil {
		return nil, err
	}
	if err := r.Create(ctx, secret); err != nil {
		return nil, err
	}
	return ca, nil
}

func (r *MattermostPluginReconciler) reconcileCoreGatewayService(ctx context.Context, mm *mmv1beta.Mattermost) error {
	desired := pluginres.BuildCoreGatewayService(mm)
	existing := &corev1.Service{}
	err := r.Get(ctx, types.NamespacedName{Name: desired.Name, Namespace: desired.Namespace}, existing)
	if k8sErrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(mm, desired, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	existing.Spec.Selector = desired.Spec.Selector
	existing.Spec.Ports = desired.Spec.Ports
	existing.Labels = desired.Labels
	return r.Update(ctx, existing)
}

func (r *MattermostPluginReconciler) reconcileCoreGatewayTLS(ctx context.Context, mm *mmv1beta.Mattermost, ca *plugintls.CABundle) error {
	secretName := mmv2alpha1.CoreGatewayTLSSecretName(mm.Name)
	san := mmv2alpha1.CoreGatewayHost(mm.Namespace)
	now := r.now()

	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: secretName, Namespace: mm.Namespace}, existing)
	if err == nil {
		renew, _ := plugintls.NeedsRenewal(existing.Data, ca, san, now, plugintls.DefaultRotateBefore)
		if !renew {
			return nil
		}
		leaf, err := plugintls.MintLeaf(ca, san, now, plugintls.DefaultLeafValidity)
		if err != nil {
			return err
		}
		existing.Data = leaf.SecretData()
		return r.Update(ctx, existing)
	}
	if !k8sErrors.IsNotFound(err) {
		return err
	}

	leaf, err := plugintls.MintLeaf(ca, san, now, plugintls.DefaultLeafValidity)
	if err != nil {
		return err
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: mm.Namespace,
			Labels:    mmv1beta.MattermostResourceLabels(mm.Name),
		},
		Type: corev1.SecretTypeTLS,
		Data: leaf.SecretData(),
	}
	if err := controllerutil.SetControllerReference(mm, secret, r.Scheme); err != nil {
		return err
	}
	return r.Create(ctx, secret)
}

func (r *MattermostPluginReconciler) reconcilePluginTLS(ctx context.Context, p *mmv2alpha1.MattermostPlugin, ca *plugintls.CABundle) (string, *mmv2alpha1.PluginTLSStatus, error) {
	mode := p.Spec.TLS.Mode
	if mode == "" {
		mode = mmv2alpha1.PluginTLSModeOperatorCA
	}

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

	san := mmv2alpha1.PluginSAN(p.Spec.PluginID, p.Namespace)
	now := r.now()

	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Name: secretName, Namespace: p.Namespace}, existing)
	if err == nil {
		renew, parsed := plugintls.NeedsRenewal(existing.Data, ca, san, now, rotateBefore)
		if !renew && parsed != nil {
			notAfter := metav1.NewTime(parsed.NotAfter)
			return secretName, &mmv2alpha1.PluginTLSStatus{
				ActiveCAGeneration: ca.Generation,
				LeafNotAfter:       &notAfter,
				DualRootActive:     ca.DualRootActive(),
				SecretName:         secretName,
			}, nil
		}
		leaf, err := plugintls.MintLeaf(ca, san, now, plugintls.DefaultLeafValidity)
		if err != nil {
			return "", nil, err
		}
		existing.Data = leaf.SecretData()
		if err := r.Update(ctx, existing); err != nil {
			return "", nil, err
		}
		notAfter := metav1.NewTime(leaf.NotAfter)
		return secretName, &mmv2alpha1.PluginTLSStatus{
			ActiveCAGeneration: ca.Generation,
			LeafNotAfter:       &notAfter,
			DualRootActive:     ca.DualRootActive(),
			SecretName:         secretName,
		}, nil
	}
	if !k8sErrors.IsNotFound(err) {
		return "", nil, err
	}

	leaf, err := plugintls.MintLeaf(ca, san, now, plugintls.DefaultLeafValidity)
	if err != nil {
		return "", nil, err
	}
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      secretName,
			Namespace: p.Namespace,
			Labels:    pluginres.ResourceLabels(p),
		},
		Type: corev1.SecretTypeTLS,
		Data: leaf.SecretData(),
	}
	if err := controllerutil.SetControllerReference(p, secret, r.Scheme); err != nil {
		return "", nil, err
	}
	if err := r.Create(ctx, secret); err != nil {
		return "", nil, err
	}
	notAfter := metav1.NewTime(leaf.NotAfter)
	return secretName, &mmv2alpha1.PluginTLSStatus{
		ActiveCAGeneration: ca.Generation,
		LeafNotAfter:       &notAfter,
		DualRootActive:     ca.DualRootActive(),
		SecretName:         secretName,
	}, nil
}

func (r *MattermostPluginReconciler) reconcileDatabase(ctx context.Context, p *mmv2alpha1.MattermostPlugin) (string, *mmv2alpha1.PluginDatabaseStatus, error) {
	if !p.RequiresDatabase() {
		r.setCondition(p, ConditionSharedRoleWarn, metav1.ConditionFalse, "NotShared", "Plugin does not use shared-role fallback")
		return "", &mmv2alpha1.PluginDatabaseStatus{
			RotationState: mmv2alpha1.RotationStateIdle,
		}, nil
	}

	if p.Spec.Database.SharedRoleOptIn {
		r.setCondition(p, ConditionSharedRoleWarn, metav1.ConditionTrue, "SharedRoleFallback",
			"Discouraged db:shared_role fallback active; plugin shares Core's DB user")
		secretName := p.Spec.Database.SharedCoreDBSecretName
		if secretName == "" {
			secretName = p.Spec.Database.ExistingSecret
		}
		if secretName == "" {
			return "", nil, fmt.Errorf("database.sharedCoreDBSecretName or database.existingSecret is required when sharedRoleOptIn is true")
		}
		mirroredVersion := ""
		coreSecret := &corev1.Secret{}
		if err := r.Get(ctx, types.NamespacedName{Name: secretName, Namespace: p.Namespace}, coreSecret); err == nil {
			mirroredVersion = coreSecret.ResourceVersion
		} else if !k8sErrors.IsNotFound(err) {
			return "", nil, err
		}
		return secretName, &mmv2alpha1.PluginDatabaseStatus{
			RotationState:         mmv2alpha1.RotationStateIdle,
			SecretName:            secretName,
			IsolationLevel:        "shared",
			MirroredSecretVersion: mirroredVersion,
		}, nil
	}
	r.setCondition(p, ConditionSharedRoleWarn, metav1.ConditionFalse, "NotShared", "Plugin uses dedicated DB credentials")

	if p.Spec.Database.ExistingSecret != "" {
		return p.Spec.Database.ExistingSecret, &mmv2alpha1.PluginDatabaseStatus{
			RotationState:  mmv2alpha1.RotationStateIdle,
			SecretName:     p.Spec.Database.ExistingSecret,
			IsolationLevel: "isolated",
		}, nil
	}
	if p.Spec.Database.ExternalDsnSecret != "" {
		if p.EffectiveDatabaseTier() != mmv2alpha1.PluginDatabaseTierOwnTables {
			return "", nil, fmt.Errorf("database.externalDsnSecret is only permitted when database.tier is own_tables")
		}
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
		IsolationLevel: "isolated",
	}
	if p.Status.Database != nil && p.Status.Database.DSNGeneration > 0 {
		status = *p.Status.Database.DeepCopy()
		status.SecretName = dbSecretName
		if status.IsolationLevel == "" {
			status.IsolationLevel = "isolated"
		}
	}

	if pluginres.NeedsProvisionerJob(p) {
		ensureJob := pluginres.BuildProvisionerJob(p, 1)
		if err := r.ensureJobExists(ctx, p, ensureJob); err != nil {
			return "", nil, err
		}
		if status.ProvisionerJobName == "" {
			status.ProvisionerJobName = ensureJob.Name
		}

		// Evaluate paired-role rotation state machine (idle -> overlapping -> converged -> idle).
		rotateSucceeded := false
		if status.RotationState == mmv2alpha1.RotationStateOverlapping && status.ProvisionerJobName != "" {
			rotateSucceeded = r.isJobSucceeded(ctx, p.Namespace, status.ProvisionerJobName)
		}
		disableSucceeded := false
		if status.RotationState == mmv2alpha1.RotationStateConverged && status.DisableJobName != "" {
			disableSucceeded = r.isJobSucceeded(ctx, p.Namespace, status.DisableJobName)
		}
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

func (r *MattermostPluginReconciler) ensureJobExists(ctx context.Context, p *mmv2alpha1.MattermostPlugin, job *batchv1.Job) error {
	existing := &batchv1.Job{}
	err := r.Get(ctx, types.NamespacedName{Name: job.Name, Namespace: job.Namespace}, existing)
	if k8sErrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(p, job, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, job)
	}
	return err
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
		if err := controllerutil.SetControllerReference(owner, desired, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	desired.SetResourceVersion(existing.GetResourceVersion())
	if err := controllerutil.SetControllerReference(owner, desired, r.Scheme); err != nil {
		return err
	}
	return r.Update(ctx, desired)
}

func (r *MattermostPluginReconciler) reconcileServiceAccount(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	desired := pluginres.BuildServiceAccount(p)
	existing := &corev1.ServiceAccount{}
	err := r.Get(ctx, types.NamespacedName{Name: desired.Name, Namespace: desired.Namespace}, existing)
	if k8sErrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(p, desired, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	existing.AutomountServiceAccountToken = desired.AutomountServiceAccountToken
	existing.Labels = desired.Labels
	return r.Update(ctx, existing)
}

func (r *MattermostPluginReconciler) reconcileNetworkPolicy(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	desired := pluginres.BuildNetworkPolicy(p)

	existing := &networkingv1.NetworkPolicy{}
	err := r.Get(ctx, types.NamespacedName{Name: resName, Namespace: p.Namespace}, existing)
	if desired == nil {
		// Customer opted into existingPolicy: remove any Operator-managed NetworkPolicy.
		if err == nil && metav1.IsControlledBy(existing, p) {
			return r.Delete(ctx, existing)
		}
		if k8sErrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	if k8sErrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(p, desired, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	existing.Spec = desired.Spec
	existing.Labels = desired.Labels
	return r.Update(ctx, existing)
}

func (r *MattermostPluginReconciler) reconcileHeadlessService(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	desired := pluginres.BuildHeadlessService(p)
	existing := &corev1.Service{}
	err := r.Get(ctx, types.NamespacedName{Name: desired.Name, Namespace: desired.Namespace}, existing)
	if k8sErrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(p, desired, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	existing.Spec.Selector = desired.Spec.Selector
	existing.Spec.Ports = desired.Spec.Ports
	existing.Spec.PublishNotReadyAddresses = desired.Spec.PublishNotReadyAddresses
	existing.Labels = desired.Labels
	return r.Update(ctx, existing)
}

func (r *MattermostPluginReconciler) reconcileDeployment(ctx context.Context, p *mmv2alpha1.MattermostPlugin, tlsSecretName, dbSecretName string, dbStatus *mmv2alpha1.PluginDatabaseStatus) (*appsv1.Deployment, error) {
	desired := pluginres.BuildPluginDeploymentWithImages(p, tlsSecretName, dbSecretName, r.DefaultLoaderImage, r.DefaultRunnerImage)
	if dbStatus != nil && dbStatus.MirroredSecretVersion != "" {
		if desired.Spec.Template.Annotations == nil {
			desired.Spec.Template.Annotations = map[string]string{}
		}
		desired.Spec.Template.Annotations[pluginres.AnnotationSharedDBSecretVersion] = dbStatus.MirroredSecretVersion
	}
	existing := &appsv1.Deployment{}
	err := r.Get(ctx, types.NamespacedName{Name: desired.Name, Namespace: desired.Namespace}, existing)
	if k8sErrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(p, desired, r.Scheme); err != nil {
			return nil, err
		}
		if err := r.Create(ctx, desired); err != nil {
			return nil, err
		}
		return desired, nil
	}
	if err != nil {
		return nil, err
	}
	// Preserve live replica count when HPA owns scaling so the reconciler never fights HPA.
	if p.Spec.Autoscaling != nil && p.Spec.Autoscaling.Enabled && existing.Spec.Replicas != nil {
		desired.Spec.Replicas = existing.Spec.Replicas
	}
	// Preserve non-Operator pod template annotations (e.g. kubectl.kubernetes.io/restartedAt
	// from `kubectl rollout restart`) while letting Operator-owned annotations win.
	if len(existing.Spec.Template.Annotations) > 0 {
		if desired.Spec.Template.Annotations == nil {
			desired.Spec.Template.Annotations = make(map[string]string, len(existing.Spec.Template.Annotations))
		}
		for k, v := range existing.Spec.Template.Annotations {
			if k == pluginres.AnnotationSharedDBSecretVersion {
				continue
			}
			if _, owned := desired.Spec.Template.Annotations[k]; !owned {
				desired.Spec.Template.Annotations[k] = v
			}
		}
	}
	existing.Spec = desired.Spec
	existing.Labels = desired.Labels
	if err := r.Update(ctx, existing); err != nil {
		return nil, err
	}
	return existing, nil
}

func (r *MattermostPluginReconciler) reconcileHPA(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	desired := pluginres.BuildHPA(p)

	existing := &autoscalingv2.HorizontalPodAutoscaler{}
	err := r.Get(ctx, types.NamespacedName{Name: resName, Namespace: p.Namespace}, existing)
	if desired == nil {
		if err == nil && metav1.IsControlledBy(existing, p) {
			return r.Delete(ctx, existing)
		}
		if k8sErrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	if k8sErrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(p, desired, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	existing.Spec = desired.Spec
	existing.Labels = desired.Labels
	return r.Update(ctx, existing)
}

func (r *MattermostPluginReconciler) reconcilePDB(ctx context.Context, p *mmv2alpha1.MattermostPlugin) error {
	resName := mmv2alpha1.ResourceName(p.Spec.PluginID)
	desired := pluginres.BuildPodDisruptionBudget(p)

	existing := &policyv1.PodDisruptionBudget{}
	err := r.Get(ctx, types.NamespacedName{Name: resName, Namespace: p.Namespace}, existing)
	if desired == nil {
		if err == nil && metav1.IsControlledBy(existing, p) {
			return r.Delete(ctx, existing)
		}
		if k8sErrors.IsNotFound(err) {
			return nil
		}
		return err
	}

	if k8sErrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(p, desired, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	existing.Spec = desired.Spec
	existing.Labels = desired.Labels
	return r.Update(ctx, existing)
}

func (r *MattermostPluginReconciler) reconcileRegistryConfigMap(ctx context.Context, mm *mmv1beta.Mattermost) error {
	list := &mmv2alpha1.MattermostPluginList{}
	if err := r.List(ctx, list, client.InNamespace(mm.Namespace)); err != nil {
		return err
	}

	matching := make([]mmv2alpha1.MattermostPlugin, 0, len(list.Items))
	for _, item := range list.Items {
		if item.Spec.MattermostRef.Name == mm.Name {
			matching = append(matching, item)
		}
	}

	desired, err := pluginres.BuildRegistryConfigMap(mm, matching)
	if err != nil {
		return err
	}

	existing := &corev1.ConfigMap{}
	err = r.Get(ctx, types.NamespacedName{Name: desired.Name, Namespace: desired.Namespace}, existing)
	if k8sErrors.IsNotFound(err) {
		if err := controllerutil.SetControllerReference(mm, desired, r.Scheme); err != nil {
			return err
		}
		return r.Create(ctx, desired)
	}
	if err != nil {
		return err
	}
	existing.Data = desired.Data
	existing.Labels = desired.Labels
	return r.Update(ctx, existing)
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
		if err := r.Get(ctx, key, obj); err == nil {
			if metav1.IsControlledBy(obj, p) {
				if err := r.Delete(ctx, obj); err != nil && !k8sErrors.IsNotFound(err) {
					return err
				}
			}
		} else if !k8sErrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}
