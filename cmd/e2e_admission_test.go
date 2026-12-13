package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/bergerx/kubectl-status/pkg/plugin"
)

// runAdmissionSubtests is one of TestE2EParallel's topical groups (cmd/main_test.go).
// It qualifies on both of that function's criteria: the scenario below owns a namespace
// no other subtest touches (e2e-admission-*), and every object it asserts on is namespaced;
// the only cluster-scoped thing in play is the admission webhook/policy install itself, which
// is a shared onceInstaller like the CRD bundles the other groups pull in, not a fixed object
// name this test could collide on.
//
// Installing a real controller doesn't by itself keep a scenario off the pool's cluster, and
// neither does depending on metrics: the fixtures pin values that are functions of their own
// workload rather than of cluster load, and the render's relative timestamps are frozen by
// ApplyTestHack's DurationRound rather than measured.
//
// The subtests cover:
//   - ValidatingWebhookConfiguration / MutatingWebhookConfiguration rendered directly against
//     a live cluster (currently untested beyond offline --shallow fixtures).
//   - ValidatingAdmissionPolicy / ValidatingAdmissionPolicyBinding, moved/extended from
//     e2e_misc_fixture_test.go.
//   - Match targets/fixtures that aren't Pod/Deployment-specific.
func runAdmissionSubtests(t *testing.T, hackOpts []func(*plugin.RenderConfig), clientset *kubernetes.Clientset) {
	t.Run("vwc resolving", func(t *testing.T) {
		t.Parallel()
		opts := combineOpts(hackOpts, viperTestHackOpts())
		ns := "e2e-vwc"
		_, err := clientset.CoreV1().Namespaces().Create(context.TODO(),
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		t.Cleanup(func() { deleteNamespaceAndWait(t, clientset, ns) })
		require.NoError(t, err)
		applyManifestInNamespace(t, "e2e-artifacts/vwc.yaml", ns)
		cmdTest{
			args:            []string{"validatewebhookconfiguration/e2e-test-webhook", "--include-events=false", "--include-managed-fields=false", "--v", "5"},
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
		applyManifestInNamespace(t, "e2e-artifacts/mwc.yaml", ns)
		cmdTest{
			args:            []string{"mutatingwebhookconfiguration/e2e-test-webhook", "--include-events=false", "--include-managed-fields=false", "--v", "5"},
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
	t.Run("vap with pod target", func(t *testing.T) {
		t.Parallel()
		opts := combineOpts(hackOpts, viperTestHackOpts())
		ns := "e2e-vap-pod"
		_, err := clientset.CoreV1().Namespaces().Create(context.TODO(),
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		t.Cleanup(func() { deleteNamespaceAndWait(t, clientset, ns) })
		require.NoError(t, err)
		applyManifestInNamespace(t, "e2e-artifacts/vap-pod.yaml", ns)
		cmdTest{
			args:            []string{"pod/e2e-pod-with-team-label", "-n", ns, "--include-events=false", "--include-managed-fields=false", "--v", "5"},
			stdoutRegexPath: "e2e-artifacts/vap-pod.regex",
		}.assert(t, nil, opts...)
	})
}
