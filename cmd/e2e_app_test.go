package main

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"

	"github.com/bergerx/kubectl-status/pkg/plugin"
)

// runAppSubtests is one of TestE2EParallel's topical groups.
// It qualifies on both criteria: the Application scenario owns a namespace
// no other subtest touches, and every object it asserts on is namespaced.
func runAppSubtests(t *testing.T, hackOpts []func(*plugin.RenderConfig), clientset *kubernetes.Clientset, dynamicClient dynamic.Interface) {
	t.Run("Argo CD Application template renders sync status, health status, and source reference", func(t *testing.T) {
		t.Parallel()

		// The Application template renders only fields on the object itself, so the CRD is
		// enough -- no Argo CD controller is needed (and installing the full control plane on
		// every parallel run would be far heavier than this scenario warrants). Same "CRDs only"
		// reasoning as ensureVolumeSnapshotCRDs/ensureKarpenterCRDs; the status below is set
		// directly against the API, like those subtests do.
		ensureArgoCDCRDs(t)
		opts := combineOpts(hackOpts, viperTestHackOpts())

		ns := "e2e-argo-app"
		_, err := clientset.CoreV1().Namespaces().Create(context.TODO(),
			&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}, metav1.CreateOptions{})
		t.Cleanup(func() { deleteNamespaceAndWait(t, clientset, ns) })
		require.NoError(t, err)

		// Apply the Application manifest.
		applyManifestInNamespace(t, "e2e-artifacts/application-guestbook.yaml", ns)

		// The upstream Application CRD defines no status subresource (subresources: {}), so
		// status is written with a regular Update. The timestamps are arbitrary past values:
		// ApplyTestHack fixes relative durations to 1m.
		appGVR := schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"}
		app, err := dynamicClient.Resource(appGVR).Namespace(ns).Get(context.TODO(), "guestbook", metav1.GetOptions{})
		require.NoError(t, err)
		require.NoError(t, unstructured.SetNestedField(app.Object, "Synced", "status", "sync", "status"))
		require.NoError(t, unstructured.SetNestedField(app.Object, "Healthy", "status", "health", "status"))
		require.NoError(t, unstructured.SetNestedField(app.Object, "Succeeded", "status", "operationState", "phase"))
		require.NoError(t, unstructured.SetNestedField(app.Object, "2026-06-29T23:58:00Z", "status", "operationState", "startedAt"))
		require.NoError(t, unstructured.SetNestedField(app.Object, "2026-06-29T23:59:00Z", "status", "operationState", "finishedAt"))
		require.NoError(t, unstructured.SetNestedField(app.Object, "HEAD", "status", "operationState", "operation", "sync", "revision"))
		require.NoError(t, unstructured.SetNestedField(app.Object, "2026-06-29T23:59:00Z", "status", "reconciledAt"))
		_, err = dynamicClient.Resource(appGVR).Namespace(ns).Update(context.TODO(), app, metav1.UpdateOptions{})
		require.NoError(t, err)

		// Run kubectl status and verify output.
		cmdTest{
			args:            []string{"application/guestbook", "-n", ns, "--include-events=false", "--include-managed-fields=false"},
			stdoutRegexPath: "e2e-artifacts/application-guestbook.regex",
		}.assert(t, nil, opts...)
	})
}
