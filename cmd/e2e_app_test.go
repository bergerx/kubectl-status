package main

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/bergerx/kubectl-status/pkg/plugin"
	"github.com/stretchr/testify/require"
)

// runAppSubtests is one of TestE2EParallel's topical groups.
// It qualifies on both criteria: the Application scenario owns a namespace
// no other subtest touches, and every object it asserts on is namespaced.
func runAppSubtests(t *testing.T, hackOpts []func(*plugin.RenderConfig), clientset *kubernetes.Clientset) {
	t.Parallel()

	t.Run("Argo CD Application template renders sync status, health status, and source reference", func(t *testing.T) {
		t.Parallel()

		// Ensure Argo CD is installed
		ensureFlux(t) // reuse flux install infrastructure

		ns := "e2e-argo-app"
		_, err := clientset.CoreV1().Namespaces().Create(context.TODO(),
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		t.Cleanup(func() { _ = clientset.CoreV1().Namespaces().Delete(context.TODO(), ns, metav1.DeleteOptions{}) })
		require.NoError(t, err)

		// Apply the Application manifest
		applyManifestInNamespace(t, "e2e-artifacts/application-guestbook.yaml", ns)

		// Wait for the Application to be synced
		waitForInNamespace(t, "application/guestbook", "condition=Synced", ns)

		// Run kubectl status and verify output
		cmdTest{
			args:            []string{"application/guestbook", "-n", ns, "--include-events=false", "--include-managed-fields=false"},
			stdoutRegexPath: "e2e-artifacts/application-guestbook.regex",
		}.assert(t, nil, hackOpts...)
	})
}
