package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/bergerx/kubectl-status/pkg/plugin"
)

// runAdmissionSubtests is one of TestE2EParallel's topical groups (cmd/main_test.go).
// Each subtest owns a dedicated namespace no other subtest touches (e2e-vwc, e2e-mwc,
// e2e-vap, e2e-vap-binding, e2e-psa-context) and scopes its admission object to it via
// namespaceSelector (the PSA-context subtest via its namespace's own labels instead).
// The admission objects asserted on directly (WebhookConfigurations, ValidatingAdmissionPolicy)
// are cluster-scoped, so they use generateName (captured via
// createFromManifestCapturingName) rather than a fixed cluster-scoped name another subtest --
// or a leftover from an aborted earlier run -- could collide on, per CONTRIBUTING.md's
// "Parallel-Safe e2e Subtests" guidance. Webhook fixtures deliberately use failurePolicy:
// Ignore: they point at a Service that does not exist, and must never be able to deny another
// parallel subtest's writes cluster-wide while they exist.
//
// Installing a real controller doesn't by itself keep a scenario off the pool's cluster, and
// neither does depending on metrics: the fixtures pin values that are functions of their own
// workload rather than of cluster load, and the render's relative timestamps are frozen by
// ApplyTestHack's DurationRound rather than measured.
//
// The subtests cover:
//   - ValidatingWebhookConfiguration / MutatingWebhookConfiguration rendered directly against
//     a live cluster (previously untested beyond offline --shallow fixtures, which disable the
//     clientConfig.service KubeGetFirst lookup these exercise).
//   - ValidatingAdmissionPolicy rendered directly, and ValidatingAdmissionPolicyBinding
//     resolving one (moved/extended from e2e_misc_fixture_test.go).
//   - Match targets/fixtures that aren't Pod/Deployment-specific (ConfigMaps here): rendering
//     a matched Pod/Deployment to show a policy applies to it is #678's reverse-matching
//     scope, not forward coverage of these objects' own templates.
//   - The shared psa-context partial (#823) rendering a Deployment's namespace PSA labels
//     (fetched live -- the offline artifacts run --shallow/--local, where that fetch is a
//     no-op) alongside its pod template's runtimeClassName exemption hint. The static
//     kube-system/runtimeClass hints are also covered offline by tests/artifacts fixtures.
func runAdmissionSubtests(t *testing.T, hackOpts []func(*plugin.RenderConfig), clientset *kubernetes.Clientset) {
	t.Run("vwc resolving", func(t *testing.T) {
		t.Parallel()
		opts := combineOpts(hackOpts, viperTestHackOpts())
		ns := "e2e-vwc"
		_, err := clientset.CoreV1().Namespaces().Create(context.TODO(),
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		t.Cleanup(func() { deleteNamespaceAndWait(t, clientset, ns) })
		require.NoError(t, err)
		name := createFromManifestCapturingName(t, "e2e-artifacts/vwc.yaml", "validatingwebhookconfiguration")
		cmdTest{
			args:            []string{"validatingwebhookconfiguration/" + name, "--include-events=false", "--include-managed-fields=false", "--v", "5"},
			stdoutRegexPath: "e2e-artifacts/vwc.regex",
		}.assert(t, nil, opts...)
	})
	t.Run("mwc resolving", func(t *testing.T) {
		t.Parallel()
		opts := combineOpts(hackOpts, viperTestHackOpts())
		ns := "e2e-mwc"
		_, err := clientset.CoreV1().Namespaces().Create(context.TODO(),
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		t.Cleanup(func() { deleteNamespaceAndWait(t, clientset, ns) })
		require.NoError(t, err)
		name := createFromManifestCapturingName(t, "e2e-artifacts/mwc.yaml", "mutatingwebhookconfiguration")
		cmdTest{
			args:            []string{"mutatingwebhookconfiguration/" + name, "--include-events=false", "--include-managed-fields=false", "--v", "5"},
			stdoutRegexPath: "e2e-artifacts/mwc.regex",
		}.assert(t, nil, opts...)
	})
	t.Run("vap-binding-resolves-policy", func(t *testing.T) {
		t.Parallel()
		opts := combineOpts(hackOpts, viperTestHackOpts())
		// The policy itself is cluster-scoped (ValidatingAdmissionPolicy/Binding aren't
		// namespaced), but its matchConstraints.namespaceSelector in vap-binding.yaml scopes
		// enforcement to this namespace specifically -- see the comment there for why.
		ns := "e2e-vap-binding"
		_, err := clientset.CoreV1().Namespaces().Create(context.TODO(),
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		t.Cleanup(func() { deleteNamespaceAndWait(t, clientset, ns) })
		require.NoError(t, err)
		applyManifest(t, "e2e-artifacts/vap-binding.yaml")
		cmdTest{
			args:            []string{"validatingadmissionpolicybinding/e2e-require-team-label-binding", "--include-events=false", "--include-managed-fields=false", "--v", "5"},
			stdoutRegexPath: "e2e-artifacts/vap-binding.regex",
		}.assert(t, nil, opts...)
	})
	t.Run("vapbinding referencing a missing policy is flagged not found", func(t *testing.T) {
		t.Parallel()
		// Unlike a Pod's serviceAccountName, a ValidatingAdmissionPolicyBinding's policyName
		// isn't checked by admission at creation time, so the binding can be created for real
		// with a policyName that never resolves.
		opts := combineOpts(hackOpts, viperTestHackOpts())
		binding := &admissionregistrationv1.ValidatingAdmissionPolicyBinding{
			ObjectMeta: metav1.ObjectMeta{Name: "e2e-orphan-binding"},
			Spec: admissionregistrationv1.ValidatingAdmissionPolicyBindingSpec{
				PolicyName:        "e2e-does-not-exist",
				ValidationActions: []admissionregistrationv1.ValidationAction{admissionregistrationv1.Deny},
			},
		}
		_, err := clientset.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Create(context.TODO(), binding, metav1.CreateOptions{})
		require.NoError(t, err)
		t.Cleanup(func() {
			clientset.AdmissionregistrationV1().ValidatingAdmissionPolicyBindings().Delete(context.TODO(), binding.Name, metav1.DeleteOptions{})
		})

		cmdTest{
			args:            []string{"validatingadmissionpolicybinding/e2e-orphan-binding", "--include-events=false", "--include-managed-fields=false", "--v", "5"},
			stdoutRegexPath: "e2e-artifacts/vapbinding-orphan-policy.regex",
		}.assert(t, nil, opts...)
	})
	t.Run("vap resolving", func(t *testing.T) {
		t.Parallel()
		// The ValidatingAdmissionPolicy rendered directly (the binding-resolves-policy
		// subtest below only shows the Binding's one-line resolution summary). Its
		// matchConstraints target ConfigMaps in this subtest's own namespace -- see
		// vap.yaml's comment for why that scope and target kind, and why not a Pod.
		opts := combineOpts(hackOpts, viperTestHackOpts())
		ns := "e2e-vap"
		_, err := clientset.CoreV1().Namespaces().Create(context.TODO(),
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		t.Cleanup(func() { deleteNamespaceAndWait(t, clientset, ns) })
		require.NoError(t, err)
		name := createFromManifestCapturingName(t, "e2e-artifacts/vap.yaml", "validatingadmissionpolicy")
		cmdTest{
			args:            []string{"validatingadmissionpolicy/" + name, "--include-events=false", "--include-managed-fields=false", "--v", "5"},
			stdoutRegexPath: "e2e-artifacts/vap.regex",
		}.assert(t, nil, opts...)
	})
	t.Run("deployment shows fetched namespace PSA labels and runtimeClass hint", func(t *testing.T) {
		t.Parallel()
		opts := combineOpts(hackOpts, viperTestHackOpts())
		ns := "e2e-psa-context"
		_, err := clientset.CoreV1().Namespaces().Create(context.TODO(),
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
				Name: ns,
				Labels: map[string]string{
					"pod-security.kubernetes.io/enforce": "baseline",
					"pod-security.kubernetes.io/warn":    "restricted",
				},
			}}, metav1.CreateOptions{})
		t.Cleanup(func() { deleteNamespaceAndWait(t, clientset, ns) })
		require.NoError(t, err)

		// Scaled to 0 on purpose: the PSA lines under test come from the namespace labels
		// (fetched live -- the bit the offline --shallow artifacts cannot reach) and from
		// the pod template's spec alone, neither of which needs a running Pod, and staying
		// at 0 replicas keeps the fixture free of generated Pod/ReplicaSet names and
		// rollout-progress noise. "gvisor" deliberately names no RuntimeClass object: the
		// hint is spec-only ("may match"), so nothing needs to exist for it to render.
		name := "psa-context"
		zero := int32(0)
		rc := "gvisor"
		dep := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec: appsv1.DeploymentSpec{
				Replicas: &zero,
				Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": name}},
				Template: corev1.PodTemplateSpec{
					ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": name}},
					Spec: corev1.PodSpec{
						RuntimeClassName: &rc,
						Containers:       []corev1.Container{{Name: "nginx", Image: "nginx:1.25"}},
					},
				},
			},
		}
		_, err = clientset.AppsV1().Deployments(ns).Create(context.TODO(), dep, metav1.CreateOptions{})
		require.NoError(t, err)
		defer clientset.AppsV1().Deployments(ns).Delete(context.TODO(), name, metav1.DeleteOptions{})
		waitForInNamespace(t, "deployment/"+name, "condition=Available", ns)

		cmdTest{
			args:            []string{"deployment/" + name, "-n", ns, "--include-events=false", "--include-managed-fields=false", "--v", "5"},
			stdoutRegexPath: "e2e-artifacts/deployment-psa-context.regex",
		}.assert(t, nil, opts...)
	})
}
