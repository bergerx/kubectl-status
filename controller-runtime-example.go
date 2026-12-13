// +build ignore

// Example: Using controller-runtime with multiple CRDs and unstructured objects
//
// This demonstrates the "shared memory cache" pattern that operators/controllers use,
// contrasting with client-go's per-informer caches.
//
// Key differences from client-go:
// - controller-runtime uses a single shared Cache that all types share
// - The cache is always up-to-date via the manager's webhook/calligator watcher
// - Multiple controllers can share the same cache
// - You get a dynamic.Client that works with unstructured objects

package main

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/source"

	// Import all CRD types so they register with the scheme
	// In practice these would be your generated CRD clientsets
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/schema"
)

// CRD definitions - in a real project these would be your custom resources
const (
	// Example CRD 1: Foo resources
	FooGroup = "example.com"
	FooVersion = "v1"
	FooResource = "foos"

	// Example CRD 2: Bar resources  
	BarGroup = "example.org"
	BarVersion = "v1"
	BarResource = "bars"
)

// Foo represents a sample CRD - unstructured for controller-runtime
type Foo struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec FooSpec `json:"spec"`
}

type FooSpec struct {
	Replicas int32 `json:"replicas"`
	Image string `json:"image"`
}

// Bar represents another sample CRD - unstructured for controller-runtime
type Bar struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`
	Spec BarSpec `json:"spec"`
}

type BarSpec struct {
	Label string `json:"label"`
	Value int32 `json:"value"`
}

func main() {
	// Set up a manager with a shared cache
	// This creates one cache that ALL types share - this is the key difference
	// from client-go where each informer has its own cache
	ctx := context.Background()

	logOptions := zap.Options{Development: true}
	opts := manager.Options{
		Logger: &logOptions,
		// Cache configuration - this is the shared cache
		Cache: cache.Options{
			// Namespaces to watch - empty means all namespaces
			// You can also specify: Namespaces: []string{"my-ns"}
			DefaultNamespaces: []string{},
		},
	}

	mgr, err := manager.New(opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create manager: %v\n", err)
		os.Exit(1)
	}

	// Set up the shared cache
	// This is where the "shared memory" happens - all types share this cache
	if err := mgr.SetupWithManager(); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to setup cache: %v\n", err)
		os.Exit(1)
	}

	// Get the shared client that operates on the shared cache
	c := mgr.GetClient()

	// Get the dynamic client for working with unstructured objects
	dynamicClient, err := mgr.GetDynamicClient()
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to get dynamic client: %v\n", err)
		os.Exit(1)
	}

	// ==========================================
	// Example 1: Working with unstructured objects via dynamic client
	// ==========================================

	fmt.Println("=== Example 1: Dynamic client with unstructured objects ===")

	// List all Foos using the dynamic client (shared cache underneath)
	list, err := dynamicClient.Resource(schema.GroupVersionResource{
		Group:    FooGroup,
		Version:  FooVersion,
		Resource: FooResource,
	}).Namespace("default").List(ctx, metav1.ListOptions{})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to list Foos: %v\n", err)
	} else {
		fmt.Printf("Found %d Foos in shared cache\n", len(list.Items))
		for _, item := range list.Items {
			name, _ := item["metadata"].(map[string]interface{})["name"].(string)
			ns, _ := item["metadata"].(map[string]interface{})["namespace"].(string)
			replicas := 0
			if spec, ok := item["spec"].(map[string]interface{}); ok {
				if r, ok := spec["replicas"]; ok {
					replicas = int32(r.(float64))
				}
			}
			fmt.Printf("  - %s/%s (replicas: %d)\n", ns, name, replicas)
		}
	}

	// ==========================================
	// Example 2: Creating objects in the shared cache
	// ==========================================

	fmt.Println("\n=== Example 2: Creating objects in shared cache ===")

	// Create a Foo object
	foo := &Foo{
		TypeMeta: metav1.TypeMeta{
			APIVersion: fmt.Sprintf("%s/%s", FooGroup, FooVersion),
			Kind:       "Foo",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-foo",
			Namespace: "default",
		},
		Spec: FooSpec{
			Replicas: 3,
			Image:    "nginx:latest",
		},
	}

	fooKey := client.ObjectKey{
		Namespace: "default",
		Name:      "my-foo",
	}

	if err := c.Create(ctx, foo); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create Foo: %v\n", err)
	} else {
		fmt.Printf("Created Foo: %s/%s\n", foo.Namespace, foo.Name)
	}

	// Create a Bar object (different CRD, same shared cache)
	bar := &Bar{
		TypeMeta: metav1.TypeMeta{
			APIVersion: fmt.Sprintf("%s/%s", BarGroup, BarVersion),
			Kind:       "Bar",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "my-bar",
			Namespace: "default",
		},
		Spec: BarSpec{
			Label: "app",
			Value: 42,
		},
	}

	barKey := client.ObjectKey{
		Namespace: "default",
		Name:      "my-bar",
	}

	if err := c.Create(ctx, bar); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create Bar: %v\n", err)
	} else {
		fmt.Printf("Created Bar: %s/%s\n", bar.Namespace, bar.Name)
	}

	// ==========================================
	// Example 3: Reading from shared cache
	// ==========================================

	fmt.Println("\n=== Example 3: Reading from shared cache ===")

	// Read back the Foo we just created
	cachedFoo := &Foo{}
	if err := c.Get(ctx, fooKey, cachedFoo); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to get Foo: %v\n", err)
	} else {
		fmt.Printf("Got Foo from shared cache: replicas=%d, image=%s\n", cachedFoo.Spec.Replicas, cachedFoo.Spec.Image)
	}

	// Read the Bar from the same shared cache
	cachedBar := &Bar{}
	if err := c.Get(ctx, barKey, cachedBar); err != nil {
		fmt.Fprintf(os.Stderr, "Failed to get Bar: %v\n", err)
	} else {
		fmt.Printf("Got Bar from shared cache: label=%s, value=%d\n", cachedBar.Spec.Label, cachedBar.Spec.Value)
	}

	// ==========================================
	// Example 4: Controller pattern with shared informer
	// ==========================================

	fmt.Println("\n=== Example 4: Controller with shared informer ===")

	// Create a controller that watches Foo resources
	// All types share the same underlying watcher - this is the key advantage
	fooController, err := controller.New("foo-controller", mgr, controller.Options{
		Reconciler: &fooReconciler{client: c},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create controller: %v\n", err)
	}

	// Watch for Foo changes using the shared Informer
	// The cache automatically watches for this type
	_, err = fooController.Watch(source.Kind(&Foo{}))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to set up watch: %v\n", err)
	}

	// Also watch Bar resources in the same shared cache
	barController, err := controller.New("bar-controller", mgr, controller.Options{
		Reconciler: &barReconciler{client: c},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to create bar controller: %v\n", err)
	}

	_, err = barController.Watch(source.Kind(&Bar{}))
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to set up bar watch: %v\n", err)
	}

	fmt.Println("Controllers watching Foo and Bar via shared cache")

	// ==========================================
	// Example 5: Cache statistics
	// ==========================================

	fmt.Println("\n=== Example 5: Cache statistics ===")
	cache := mgr.GetCache()
	if cache != nil {
		// controller-runtime cache provides size info
		fmt.Printf("Cache size: %d items\n", cache.Size())
	}

	// Wait a bit for things to settle
	time.Sleep(2 * time.Second)

	fmt.Println("\n=== Done! ===")
}

// fooReconciler implements controller.Reconciler for Foo resources
type fooReconciler struct {
	client client.Client
}

func (r *fooReconciler) Reconcile(ctx context.Context, request client.Request) (client.Response, error) {
	// Get the Foo object from the shared cache
	foo := &Foo{}
	err := r.client.Get(ctx, request.NamespacedName, foo)
	if err != nil {
		return client.IgnoreNotFound(err), nil
	}

	// Your reconciliation logic here
	// You have access to the shared cache state via r.client

	fmt.Printf("Reconciling Foo: %s/%s (replicas=%d)\n",
		foo.Namespace, foo.Name, foo.Spec.Replicas)

	return client.Response{}, nil
}

// barReconciler implements controller.Reconciler for Bar resources
type barReconciler struct {
	client client.Client
}

func (r *barReconciler) Reconcile(ctx context.Context, request client.Request) (client.Response, error) {
	// Get the Bar object from the shared cache
	bar := &Bar{}
	err := r.client.Get(ctx, request.NamespacedName, bar)
	if err != nil {
		return client.IgnoreNotFound(err), nil
	}

	fmt.Printf("Reconciling Bar: %s/%s (label=%s, value=%d)\n",
		bar.Namespace, bar.Name, bar.Spec.Label, bar.Spec.Value)

	return client.Response{}, nil
}
