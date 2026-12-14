// All exported template methods in this file should have a check if includes are enabled.

package plugin

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/pmezard/go-difflib/difflib"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	netv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/klog/v2"
	"k8s.io/kubectl/pkg/polymorphichelpers"

	"github.com/bergerx/kubectl-status/pkg/input"
)

// LiveQueriesDisabled reports whether this render should avoid contacting the apiserver.
// True for --shallow (user opted out of extra queries) and --local (there is no live
// cluster backing the rendered object at all). Used both from Go template functions
// below and directly from templates in place of `.Config.GetBool "shallow"`.
func (r RenderableObject) LiveQueriesDisabled() bool {
	return r.Config.GetBool("shallow") || r.Config.GetBool("local")
}

// SharedCacheKey is the viper key under which the shared object cache is stored.
const SharedCacheKey = "sharedCache"

// sharedCacheKey returns the viper key for the shared cache entry for this resource.
// The key format is "kind/namespace/name" for specific objects, or just "kind" for list results.
// Viper lowercases map keys when they are Set, so the key is lowercased here as well to keep
// lookups consistent with entries written through viper.Config.Set.
func sharedCacheKey(r RenderableObject, kind string) string {
	namespace := r.Namespace()
	name := r.Name()
	if namespace != "" {
		return strings.ToLower(kind + "/" + namespace + "/" + name)
	}
	return strings.ToLower(kind)
}

// sharedCacheLookup checks the viper shared cache for a previously cached object.
// Returns the cached object if found, otherwise nil.
func sharedCacheLookup(r RenderableObject, kind string) input.Objects {
	if r.Config == nil {
		return nil
	}
	v := r.Config.Get(SharedCacheKey)
	if v == nil {
		return nil
	}
	cacheMap, ok := v.(map[string]interface{})
	if !ok {
		return nil
	}
	cached, ok := cacheMap[sharedCacheKey(r, kind)]
	if !ok {
		return nil
	}
	cachedMap, ok := cached.(map[string]interface{})
	if !ok {
		return nil
	}
	objects := make(input.Objects, 0, len(cachedMap))
	for _, value := range cachedMap {
		obj, ok := value.(input.Object)
		if !ok {
			// A malformed entry must not take down a render; just skip it.
			continue
		}
		objects = append(objects, obj)
	}
	return objects
}

func (r RenderableObject) KubeGet(namespace string, args ...string) (out []RenderableObject) {
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("processing KubeGet", "r", r, "namespace", namespace, "args", args)
	objects, err := r.repo.Objects(namespace, args, "")
	if err != nil {
		klog.V(3).ErrorS(err, "ignoring resource error", "r", r, "namespace", namespace, "args", args)
	}
	return r.objectsToRenderableObjects(objects)
}

func (r RenderableObject) objectsToRenderableObjects(objects input.Objects) (out []RenderableObject) {
	for _, obj := range objects {
		nr := r.newRenderableObject(obj)
		out = append(out, nr)
	}
	return out
}

// KubeGetFirst returns a new RenderableObject with a nil Object when no object found.
func (r RenderableObject) KubeGetFirst(namespace string, args ...string) RenderableObject {
	nr := r.newRenderableObject(nil)
	if r.LiveQueriesDisabled() {
		return nr
	}
	klog.V(5).InfoS("called template method KubeGetFirst",
		"namespace", namespace, "args", args)
	// Fetch from repo - the shared cache in viper is available for template functions
	// to check, but we use the repo for the actual object data
	var err error
	nr.Object, err = r.repo.FirstObject(namespace, args, "")
	if err != nil {
		klog.V(3).ErrorS(err, "KubeGetFirst failed",
			"namespace", namespace, "args", args)
	}
	return nr
}

// KubeGetByLabelsMap returns results similar to this:
//
//	> kubectl get -n {namespace} {resourceType} -l {label_key=label_val,...}
func (r RenderableObject) KubeGetByLabelsMap(namespace, resourceType string, labels map[string]interface{}) (out []RenderableObject) {
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called template method KubeGetByLabelsMap",
		"r", r, "namespace", namespace, "labels", labels)
	var labelPairs []string
	for k, v := range labels {
		labelPairs = append(labelPairs, fmt.Sprintf("%s=%s", k, v))
	}
	selector := strings.Join(labelPairs, ",")
	unstructuredObjects, err := r.repo.Objects(namespace, []string{resourceType}, selector)
	if err != nil {
		klog.V(3).ErrorS(err, "error querying labels",
			"r", r, "namespace", namespace, "labels", labels)
		return
	}
	return r.objectsToRenderableObjects(unstructuredObjects)
}

func (r RenderableObject) KubeGetEvents() RenderableObject {
	nr := r.newRenderableObject(nil)
	if r.LiveQueriesDisabled() {
		return nr
	}
	klog.V(5).InfoS("called KubeGetEvents", "r", r)
	eventList, err := r.repo.ObjectEvents(&r.Unstructured)
	if err != nil {
		klog.V(3).ErrorS(err, "error getting events", "r", r)
		return nr
	}
	unstructuredEvents, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&eventList)
	nr.Object = unstructuredEvents // TODO: convert input.Events to return Objects
	return nr
}

// OwnersResult is the result of resolving an object's ownerReferences: the owner objects that
// could be found, plus any ownerReferences whose owner no longer exists (orphans).
type OwnersResult struct {
	Owners  []RenderableObject
	Orphans []metav1.OwnerReference
}

// KubeGetOwners resolves the Owner references of an object, returning both the owners that
// could be found and any ownerReferences left dangling because their owner no longer exists.
func (r RenderableObject) KubeGetOwners() (out OwnersResult) {
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("KubeGetOwners called KubeGetOwners", "r", r)
	owners, orphans, err := r.repo.Owners(r.Object)
	if err != nil {
		klog.V(3).ErrorS(err, "error getting owners", "r", r)
	}
	out.Owners = r.objectsToRenderableObjects(owners)
	out.Orphans = orphans
	return out
}

func (r RenderableObject) KubeGetIngressesMatchingService(namespace, svcName string) (out []RenderableObject) {
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetIngressesMatchingService",
		"r", r, "namespace", namespace, "svcName", svcName)
	ingresses, err := r.repo.Ingresses(namespace)
	if err != nil {
		klog.V(3).ErrorS(err, "error listing ingresses", "r", r, "namespace", namespace)
		return
	}
	for _, ing := range ingresses.Items {
		if doesIngressUseService(ing, svcName) {
			ing.SetGroupVersionKind(netv1.SchemeGroupVersion.WithKind("Ingress"))
			ingUnstructured, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&ing)
			out = append(out, r.newRenderableObject(ingUnstructured))
		}
	}
	return
}

func doesIngressUseService(ing netv1.Ingress, svcName string) bool {
	for _, rule := range ing.Spec.Rules {
		if rule.HTTP == nil {
			continue
		}
		for _, path := range rule.HTTP.Paths {
			if path.Backend.Service.Name == svcName {
				return true
			}
		}
	}
	return false
}

// KubeGetRoutesMatchingService lists Gateway API route resources (HTTPRoute, GRPCRoute, TCPRoute,
// UDPRoute, TLSRoute) whose spec.rules[].backendRefs[] reference the given Service. All 5 route
// kinds share the same rules[].backendRefs[].name shape, so a single implementation covers them.
func (r RenderableObject) KubeGetRoutesMatchingService(namespace, svcName string) (out []RenderableObject) {
	for _, resourceType := range []string{"httproutes", "grpcroutes", "tcproutes", "udproutes", "tlsroutes"} {
		out = append(out, r.kubeGetRoutesMatchingService(namespace, svcName, resourceType)...)
	}
	return
}

func (r RenderableObject) kubeGetRoutesMatchingService(namespace, svcName, resourceType string) (out []RenderableObject) {
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called kubeGetRoutesMatchingService",
		"r", r, "namespace", namespace, "svcName", svcName, "resourceType", resourceType)
	objects, err := r.repo.Objects(namespace, []string{resourceType}, "")
	if err != nil {
		// Most clusters don't install the experimental route kinds (TCPRoute, UDPRoute, TLSRoute),
		// and some don't have Gateway API at all, so a missing CRD here is expected, not an error.
		klog.V(4).InfoS("failed to list routes, the CRD is likely not installed",
			"r", r, "namespace", namespace, "resourceType", resourceType, "err", err)
		return
	}
	for _, obj := range objects {
		if doesRouteUseService(obj, namespace, svcName) {
			out = append(out, r.newRenderableObject(obj))
		}
	}
	return
}

func doesRouteUseService(obj input.Object, routeNamespace, svcName string) bool {
	rules, found, _ := unstructured.NestedSlice(obj, "spec", "rules")
	if !found {
		return false
	}
	for _, ruleRaw := range rules {
		rule, ok := ruleRaw.(map[string]interface{})
		if !ok {
			continue
		}
		backendRefs, found, _ := unstructured.NestedSlice(rule, "backendRefs")
		if !found {
			continue
		}
		for _, refRaw := range backendRefs {
			ref, ok := refRaw.(map[string]interface{})
			if !ok {
				continue
			}
			if name, _ := ref["name"].(string); name != svcName {
				continue
			}
			if kind, _ := ref["kind"].(string); kind != "" && kind != "Service" {
				continue
			}
			if group, _ := ref["group"].(string); group != "" {
				continue
			}
			if refNamespace, _ := ref["namespace"].(string); refNamespace != "" && refNamespace != routeNamespace {
				continue
			}
			return true
		}
	}
	return false
}

func (r RenderableObject) KubeGetServicesMatchingLabels(namespace string, labels map[string]interface{}) (out []RenderableObject) {
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetServicesMatchingLabels", "r", r, "namespace", namespace, "labels", labels)
	castedLabels := make(map[string]string, len(labels))
	for k, v := range labels {
		castedLabels[k] = v.(string)
	}
	klog.V(5).InfoS("casted labels values into string", "r", r, "castedLabels", castedLabels)
	svcs, err := r.repo.Services(r.Namespace())
	if err != nil {
		klog.V(3).ErrorS(err, "error listing services", "r", r, "namespace", namespace)
		return out
	}
	for _, svc := range svcs.Items {
		if doesServiceMatchLabels(svc, castedLabels) {
			svc.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Service"))
			svcUnstructured, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&svc)
			out = append(out, r.newRenderableObject(svcUnstructured))
		}
	}
	return out
}

// KubeGetPodDisruptionBudgetsMatchingLabels returns all PodDisruptionBudgets in namespace whose
// spec.selector matches the given label set. PDB spec.selector is a full metav1.LabelSelector
// (matchLabels + matchExpressions), unlike Service selectors, so this uses real
// LabelSelectorAsSelector/.Matches semantics rather than the isSubset helper. An empty selector
// (spec.selector: {}) is valid in policy/v1 and matches every pod in the namespace, unlike the
// removed policy/v1beta1 where it matched none -- policy/v1beta1 is no longer served as of
// Kubernetes 1.25, so that legacy case isn't handled here.
func (r RenderableObject) KubeGetPodDisruptionBudgetsMatchingLabels(namespace string, labels_ map[string]interface{}) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetPodDisruptionBudgetsMatchingLabels", "r", r, "namespace", namespace, "labels", labels_)
	castedLabels := make(map[string]string, len(labels_))
	for k, v := range labels_ {
		castedLabels[k] = fmt.Sprintf("%v", v)
	}
	targetSet := labels.Set(castedLabels)
	pdbs, err := r.repo.Objects(namespace, []string{"poddisruptionbudgets"}, "")
	if err != nil {
		klog.V(3).ErrorS(err, "error listing poddisruptionbudgets", "r", r, "namespace", namespace)
		return
	}
	for _, obj := range pdbs {
		selMap, found, err := unstructured.NestedMap(obj, "spec", "selector")
		if err != nil || !found {
			continue
		}
		ls := &metav1.LabelSelector{}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(selMap, ls); err != nil {
			continue
		}
		sel, err := metav1.LabelSelectorAsSelector(ls)
		if err != nil {
			continue
		}
		if sel.Matches(targetSet) {
			out = append(out, r.newRenderableObject(obj))
		}
	}
	return out
}

func (r RenderableObject) KubeGetServicesMatchingPod(namespace, podName string) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetServicesMatchingPod", "r", r, "namespace", namespace, "podName", podName)
	endpointSlices, err := r.repo.EndpointSlices(r.Namespace())
	if err != nil {
		klog.V(3).ErrorS(err, "error listing endpointslices", "r", r, "namespace", namespace)
		return
	}
	for _, eps := range endpointSlices.Items {
		matched := false
		for _, endpoint := range eps.Endpoints {
			if endpoint.TargetRef != nil && endpoint.TargetRef.Kind == "Pod" && endpoint.TargetRef.Name == podName {
				matched = true
				break
			}
		}
		if matched {
			svcName := eps.Labels[discoveryv1.LabelServiceName]
			if svcName == "" {
				continue
			}
			svc, err := r.repo.Service(r.Namespace(), svcName)
			if err != nil {
				klog.V(3).ErrorS(err, "error getting matching service", "r", r, "namespace", namespace, "name", svcName)
				continue
			}
			svc.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Service"))
			svcUnstructured, _ := runtime.DefaultUnstructuredConverter.ToUnstructured(&svc)
			out = append(out, r.newRenderableObject(svcUnstructured))
		}
	}
	return out
}

// KubeGetEndpointSlicesForService returns EndpointSlices associated with the given service.
func (r RenderableObject) KubeGetEndpointSlicesForService(namespace, serviceName string) (out []RenderableObject) {
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetEndpointSlicesForService", "r", r, "namespace", namespace, "serviceName", serviceName)
	selector := discoveryv1.LabelServiceName + "=" + serviceName
	objects, err := r.repo.Objects(namespace, []string{"endpointslices"}, selector)
	if err != nil {
		klog.V(3).ErrorS(err, "error listing endpointslices for service", "r", r, "namespace", namespace, "serviceName", serviceName)
		return
	}
	return r.objectsToRenderableObjects(objects)
}

// kubeListPolicies lists resourceType objects in namespace (or cluster-wide when namespace is
// ""), logging and swallowing any listing error -- including "CRD not registered" for the
// optional CNI/Calico resource types used by the KubeGet*MatchingPod family below -- so callers
// degrade to "no policies found" rather than failing the render.
func (r RenderableObject) kubeListPolicies(namespace, resourceType string) input.Objects {
	policies, err := r.repo.Objects(namespace, []string{resourceType}, "")
	if err != nil {
		klog.V(3).ErrorS(err, "error listing "+resourceType, "r", r, "namespace", namespace)
		return nil
	}
	return policies
}

// kubeGetPoliciesMatching is the shared list+filter+append skeleton behind the
// KubeGet*MatchingPod family below: list resourceType objects via kubeListPolicies and keep only
// those for which match returns true. Each caller differs only in which resource type to list and
// how to decide whether a given object matches its Pod, supplied here as match.
func (r RenderableObject) kubeGetPoliciesMatching(namespace, resourceType string, match func(obj map[string]interface{}) bool) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	for _, obj := range r.kubeListPolicies(namespace, resourceType) {
		if match(obj) {
			out = append(out, r.newRenderableObject(obj))
		}
	}
	return out
}

// KubeGetNetworkPoliciesMatchingPod returns all NetworkPolicies in namespace whose
// spec.podSelector matches podLabels -- the mirror direction of KubeGetServicesMatchingPod: a
// Service's selector is matched against a Pod's labels via endpoints, but a NetworkPolicy has no
// reference back to the Pods it covers, so every policy in the Pod's namespace has to be listed
// and its podSelector checked client-side. See networkPolicySelectsPod for the selector-matching
// semantics.
func (r RenderableObject) KubeGetNetworkPoliciesMatchingPod(namespace string, podLabels map[string]interface{}) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetNetworkPoliciesMatchingPod", "r", r, "namespace", namespace, "podLabels", podLabels)
	castedLabels := stringifyLabels(podLabels)
	return r.kubeGetPoliciesMatching(namespace, "networkpolicies", func(obj map[string]interface{}) bool {
		spec, found, err := unstructured.NestedMap(obj, "spec")
		if err != nil || !found {
			return false
		}
		return networkPolicySelectsPod(spec, castedLabels)
	})
}

// KubeGetGatekeeperConstraintsMatchingNamespace returns every live Gatekeeper Constraint (of any
// kind an installed ConstraintTemplate declares) whose spec.match would admit objects created in
// this Namespace, per gatekeeperConstraintMatchesNamespace. There is no single "constraint"
// resource to list -- Gatekeeper generates one CRD per ConstraintTemplate (K8sRequiredLabels,
// K8sAllowedRepos, ...) -- so every installed ConstraintTemplate's declared Kind is discovered
// first and then listed in turn. Called on the Namespace RenderableObject itself (like
// KubeGetEvents), not given one as a parameter, since it only ever makes sense for the object
// being rendered.
// gatekeeperConstraintsGroup is the API group Gatekeeper serves every generated Constraint CRD
// under, regardless of which ConstraintTemplate declared it.
const gatekeeperConstraintsGroup = "constraints.gatekeeper.sh"

func (r RenderableObject) KubeGetGatekeeperConstraintsMatchingNamespace() (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetGatekeeperConstraintsMatchingNamespace", "r", r)
	namespaceName := r.Name()
	namespaceLabels := stringifyLabels(r.Labels())
	seenKinds := map[string]bool{}
	for _, ct := range r.KubeGet("", qualifyKind("ConstraintTemplate", "templates.gatekeeper.sh")) {
		kind, _, _ := unstructured.NestedString(ct.Object, "spec", "crd", "spec", "names", "kind")
		if kind == "" || seenKinds[kind] {
			continue
		}
		seenKinds[kind] = true
		// Qualified with Gatekeeper's own group: a ConstraintTemplate is free to declare a Kind
		// name that also exists elsewhere in the cluster (a CRD called "Deployment" or "Secret" is
		// nothing unusual for a policy set), and a bare Kind lets the RESTMapper resolve to
		// whichever group wins the tie -- listing unrelated objects and matching them against
		// namespace selectors they never had.
		for _, constraint := range r.KubeGet("", qualifyKind(kind, gatekeeperConstraintsGroup)) {
			matchSpec, _, _ := unstructured.NestedMap(constraint.Object, "spec", "match")
			if gatekeeperConstraintMatchesNamespace(matchSpec, namespaceName, namespaceLabels) {
				out = append(out, constraint)
			}
		}
	}
	return out
}

// KubeGetCiliumNetworkPoliciesMatchingPod returns all CiliumNetworkPolicies in namespace whose
// spec/specs endpointSelector matches podLabels -- same client-side matching approach as
// KubeGetNetworkPoliciesMatchingPod, since CiliumNetworkPolicy has no back-reference to the Pods
// it covers either. CiliumNetworkPolicy is an optional CRD (only present when Cilium is the CNI);
// when it's not registered, r.repo.Objects returns an error (unknown resource type), which is
// swallowed the same way as any other listing error below -- this degrades to "no policies found"
// rather than failing the render, exactly like the upstream NetworkPolicy helper already does when
// e.g. RBAC denies the list.
func (r RenderableObject) KubeGetCiliumNetworkPoliciesMatchingPod(namespace string, podLabels map[string]interface{}) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetCiliumNetworkPoliciesMatchingPod", "r", r, "namespace", namespace, "podLabels", podLabels)
	castedLabels := stringifyLabels(podLabels)
	return r.kubeGetPoliciesMatching(namespace, "ciliumnetworkpolicies.cilium.io", func(obj map[string]interface{}) bool {
		matches, _ := ciliumPolicySelectsPod(obj, castedLabels)
		return matches
	})
}

// KubeGetCiliumClusterwideNetworkPoliciesMatchingPod returns all CiliumClusterwideNetworkPolicies
// whose endpointSelector matches podLabels. CiliumClusterwideNetworkPolicy is cluster-scoped, so
// unlike CiliumNetworkPolicy it can select Pods in any namespace -- there's no namespace filter on
// the list, only the label match. See KubeGetCiliumNetworkPoliciesMatchingPod for the missing-CRD
// handling, which applies here identically.
func (r RenderableObject) KubeGetCiliumClusterwideNetworkPoliciesMatchingPod(podLabels map[string]interface{}) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetCiliumClusterwideNetworkPoliciesMatchingPod", "r", r, "podLabels", podLabels)
	castedLabels := stringifyLabels(podLabels)
	return r.kubeGetPoliciesMatching("", "ciliumclusterwidenetworkpolicies.cilium.io", func(obj map[string]interface{}) bool {
		matches, _ := ciliumPolicySelectsPod(obj, castedLabels)
		return matches
	})
}

// KubeGetCalicoNetworkPoliciesMatchingPod returns all Calico NetworkPolicies in namespace whose
// spec.selector matches podLabels. Calico's own NetworkPolicy kind is served under the
// crd.projectcalico.org/v1 group -- a different API group than both upstream
// networking.k8s.io/v1 NetworkPolicy and the projectcalico.org/v3 API calicoctl/the optional
// Calico API server present -- because kubectl-status only ever talks to the Kubernetes API
// server directly, and crd.projectcalico.org/v1 is what the CRD-backed ("Kubernetes datastore")
// storage actually serves there; "networkpolicies.crd.projectcalico.org" disambiguates the kind
// so the resource builder resolves the right CRD. See calicoPolicySelectsPod for why this
// evaluates Calico's own selector expression language rather than treating spec.selector as a
// Kubernetes LabelSelector. Degrades to "no policies found" the same way as
// KubeGetCiliumNetworkPoliciesMatchingPod when the CRD isn't registered.
func (r RenderableObject) KubeGetCalicoNetworkPoliciesMatchingPod(namespace string, podLabels map[string]interface{}) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetCalicoNetworkPoliciesMatchingPod", "r", r, "namespace", namespace, "podLabels", podLabels)
	castedLabels := stringifyLabels(podLabels)
	return r.kubeGetPoliciesMatching(namespace, "networkpolicies.crd.projectcalico.org", func(obj map[string]interface{}) bool {
		spec, found, err := unstructured.NestedMap(obj, "spec")
		if err != nil || !found {
			return false
		}
		return calicoPolicySelectsPod(spec, castedLabels, namespace)
	})
}

// KubeGetCalicoGlobalNetworkPoliciesMatchingPod returns all Calico GlobalNetworkPolicies whose
// spec.selector matches podLabels and whose spec.namespaceSelector (if any) accepts the Pod's
// namespace. GlobalNetworkPolicy is cluster-scoped -- an empty namespaceSelector matches every
// namespace rather than being confined to the Pod's own namespace, unlike the namespaced Calico
// NetworkPolicy case -- so the Namespace object is fetched once to evaluate namespaceSelector
// against its labels (via calicoNamespaceSelectorMatches).
func (r RenderableObject) KubeGetCalicoGlobalNetworkPoliciesMatchingPod(namespace string, podLabels map[string]interface{}) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetCalicoGlobalNetworkPoliciesMatchingPod", "r", r, "namespace", namespace, "podLabels", podLabels)
	castedLabels := stringifyLabels(podLabels)
	// Reuses the shared kubeListPolicies list call (rather than the full kubeGetPoliciesMatching
	// skeleton) because, unlike the other KubeGet*MatchingPod helpers, matching here needs an
	// extra Namespace fetch below that should only happen when there's at least one policy to
	// check against it.
	policies := r.kubeListPolicies("", "globalnetworkpolicies.crd.projectcalico.org")
	if len(policies) == 0 {
		return
	}
	ns := r.KubeGetFirst("", "Namespace", namespace)
	nsLabels := stringifyLabels(ns.Labels())
	for _, obj := range policies {
		spec, found, err := unstructured.NestedMap(obj, "spec")
		if err != nil || !found {
			continue
		}
		if !calicoPolicySelectsPod(spec, castedLabels, namespace) {
			continue
		}
		if !calicoNamespaceSelectorMatches(spec, namespace, nsLabels) {
			continue
		}
		out = append(out, r.newRenderableObject(obj))
	}
	return out
}

func doesServiceMatchLabels(svc corev1.Service, labels map[string]string) bool {
	if svc.Spec.Type == "ExternalName" {
		return false
	}
	return isSubset(svc.Spec.Selector, labels)
}

// Checks if "a" is subset of "b", returns false if "a" is empty.
func isSubset(a, b map[string]string) bool {
	if len(a) == 0 {
		return false
	}
	for k, v := range a {
		if v != b[k] {
			return false
		}
	}
	return true
}

func (r RenderableObject) KubeGetNodeStatsSummary(nodeName string) map[string]interface{} {
	if r.LiveQueriesDisabled() {
		return nil
	}
	klog.V(5).InfoS("called KubeGetNodeStatsSummary", "r", r, "node", nodeName)
	nodeStatsSummary, err := r.repo.KubeGetNodeStatsSummary(nodeName)
	if err != nil {
		klog.V(3).ErrorS(err, "failed to get node stats summary", "r", r, "node", nodeName)
		return nil
	}
	return nodeStatsSummary
}

func (r RenderableObject) KubeGetNodeConfigz(nodeName string) map[string]interface{} {
	if r.LiveQueriesDisabled() {
		return nil
	}
	klog.V(5).InfoS("called KubeGetNodeConfigz", "r", r, "node", nodeName)
	nodeConfigz, err := r.repo.KubeGetNodeConfigz(nodeName)
	if err != nil {
		klog.V(3).ErrorS(err, "failed to get node configz", "r", r, "node", nodeName)
		return nil
	}
	return nodeConfigz
}

// KubeGetNodeHealthz returns the kubelet proxy healthz body, or a description of the failure if the
// apiserver->kubelet proxy path is unreachable. The error is surfaced (not swallowed) since a failure
// here is the whole point of the check.
func (r RenderableObject) KubeGetNodeHealthz(nodeName string) string {
	if r.LiveQueriesDisabled() {
		return ""
	}
	klog.V(5).InfoS("called KubeGetNodeHealthz", "r", r, "node", nodeName)
	nodeHealthz, err := r.repo.KubeGetNodeHealthz(nodeName)
	if err != nil {
		klog.V(3).ErrorS(err, "failed to get node healthz", "r", r, "node", nodeName)
		return fmt.Sprintf("unreachable: %v", err)
	}
	return strings.TrimSpace(nodeHealthz)
}

// KubeGetPodMetrics returns the PodMetrics for the named pod. It first tries a single cluster-wide
// PodMetrics list, reused for every pod/node in the render (see AllNamespacesPodMetrics). If that's
// not available (e.g. RBAC only allows namespace-scoped access), it falls back to fetching
// PodMetrics for the whole namespace once per render, so that rendering multiple pods in the same
// namespace still only requires a single metrics.k8s.io request instead of one per pod.
func (r RenderableObject) KubeGetPodMetrics(namespace, name string) RenderableObject {
	if r.LiveQueriesDisabled() {
		return r.newRenderableObject(nil)
	}
	if allPodMetrics, err := r.repo.AllNamespacesPodMetrics(); err == nil {
		for _, obj := range allPodMetrics {
			u := unstructured.Unstructured{Object: obj}
			if u.GetNamespace() == namespace && u.GetName() == name {
				return r.newRenderableObject(obj)
			}
		}
		return r.newRenderableObject(nil)
	}
	for _, obj := range r.KubeGet(namespace, "PodMetrics") {
		if obj.Name() == name {
			return obj
		}
	}
	return r.newRenderableObject(nil)
}

// KubeGetNodeMetrics returns the NodeMetrics for the named node. It fetches NodeMetrics for the
// whole cluster once per render (via the KubeGet cache) so that rendering multiple nodes only
// requires a single metrics.k8s.io request instead of one per node.
func (r RenderableObject) KubeGetNodeMetrics(name string) RenderableObject {
	for _, obj := range r.KubeGet("", "NodeMetrics") {
		if obj.Name() == name {
			return obj
		}
	}
	return r.newRenderableObject(nil)
}

// KubeMetricsUnavailableReason reports why the metrics.k8s.io API (metrics-server) can't be used
// right now, or "" if it's healthy, so templates can tell users specifically whether it was never
// installed or is installed but unhealthy, instead of silently omitting the usage section either
// way. When live queries are disabled (--shallow or --local) no cluster call is made (per this
// file's convention) and "" (available) is assumed, so callers don't spuriously warn about
// something that was never checked.
func (r RenderableObject) KubeMetricsUnavailableReason() string {
	if r.LiveQueriesDisabled() {
		return ""
	}
	return r.repo.MetricsUnavailableReason()
}

// KubeGetContainerLogs returns up to tailLines lines of log output for the named container in the
// named pod. When previous is true it fetches logs from the container's previous (terminated)
// instance, equivalent to `kubectl logs --previous`. Returns an empty string if there are no logs
// or the fetch fails.
func (r RenderableObject) KubeGetContainerLogs(namespace, podName, containerName string, previous bool, tailLines int) string {
	if r.LiveQueriesDisabled() {
		return ""
	}
	klog.V(5).InfoS("called KubeGetContainerLogs",
		"namespace", namespace, "podName", podName, "containerName", containerName, "previous", previous)
	logs, err := r.repo.PodContainerLogs(namespace, podName, containerName, previous, int64(tailLines))
	if err != nil {
		klog.V(3).ErrorS(err, "failed to get container logs",
			"namespace", namespace, "podName", podName, "containerName", containerName, "previous", previous)
		return ""
	}
	return strings.TrimRight(logs, "\n")
}

// KubeGetNonTerminatedPodsOnNode returns details of all pods which are not in terminal status
func (r RenderableObject) KubeGetNonTerminatedPodsOnNode(nodeName string) (podList []RenderableObject) {
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetNonTerminatedPodsOnNode", "r", r, "node", nodeName)
	pods, err := r.repo.NonTerminatedPodsOnTheNode(nodeName)
	if err != nil {
		klog.V(3).ErrorS(err, "Failed getting non-terminated Pods for Node",
			"r", r, "nodeName", nodeName)
		return
	}
	return r.objectsToRenderableObjects(pods)
}

// KubeGetUnifiedDiffString generates a unified diff between given 2 resources and ignores several keys which are
// known to be creating noise in diff, see the removeFieldsThatCreateDiffNoise function to see which fields are being
// dropped.
func (r RenderableObject) KubeGetUnifiedDiffString(resourceOrKind, namespace, nameA, nameB string) string {
	if r.LiveQueriesDisabled() {
		return ""
	}
	klog.V(5).InfoS("called KubeGetUnifiedDiffString",
		"r", r, "resourceOrKind", resourceOrKind, "namespace", namespace, "nameA", nameA, "nameB", nameB)
	diff, err := r.kubeGetUnifiedDiffString(resourceOrKind, namespace, nameA, nameB)
	if err != nil {
		klog.V(3).ErrorS(err, "kubeGetUnifiedDiffString errored",
			"r", r, "resourceOrKind", resourceOrKind, "namespace", namespace, "nameA", nameA, "nameB", nameB)
	}
	return diff
}

func (r RenderableObject) kubeGetUnifiedDiffString(resourceOrKind, namespace, nameA, nameB string) (string, error) {
	gvr, err := r.repo.GVRFor(resourceOrKind)
	if err != nil {
		klog.V(3).ErrorS(err, "failed to get mapping", "resourceOrKind", resourceOrKind)
		return "", err
	}
	aKind, aBytes, aTime, err := r.getObjectDetailsForDiff(gvr, namespace, nameA)
	if err != nil {
		return "", err
	}
	bKind, bBytes, bTime, err := r.getObjectDetailsForDiff(gvr, namespace, nameB)
	if err != nil {
		return "", err
	}
	diff := difflib.UnifiedDiff{
		A:        difflib.SplitLines(string(aBytes)),
		B:        difflib.SplitLines(string(bBytes)),
		FromFile: fmt.Sprintf("a %s/%s", aKind, nameA),
		ToFile:   fmt.Sprintf("b %s/%s", bKind, nameB),
		FromDate: fmt.Sprintf("%s (%s ago)", aTime.String(), r.engine.cfg.ago(aTime)),
		ToDate:   fmt.Sprintf("%s (%s ago)", bTime.String(), r.engine.cfg.ago(bTime)),
		Context:  3,
	}
	return difflib.GetUnifiedDiffString(diff)
}

func (r RenderableObject) getObjectDetailsForDiff(gvr schema.GroupVersionResource, namespace string, name string) (string, []byte, time.Time, error) {
	object, err := r.repo.DynamicObject(gvr, namespace, name)
	if err != nil {
		klog.V(2).ErrorS(err, "failed to query object", "gvr", gvr, "namespace", namespace, "name", name)
		return "", nil, time.Time{}, err
	}
	obj := object.Unstructured()
	creationTime := obj.GetCreationTimestamp().Time
	removeFieldsThatCreateDiffNoise(obj)
	objBytes, err := json.MarshalIndent(obj, "", "  ")
	if err != nil {
		klog.V(3).ErrorS(err, "failed to parse object")
		return "", nil, time.Time{}, err
	}
	return obj.GetKind(), objBytes, creationTime, nil
}

func removeFieldsThatCreateDiffNoise(obj *unstructured.Unstructured) {
	obj.SetName("")
	obj.SetManagedFields(nil)
	obj.SetResourceVersion("")
	obj.SetUID("")
	obj.SetCreationTimestamp(metav1.Time{})
	obj.SetGeneration(0)
	unstructured.RemoveNestedField(obj.Object, "spec", "replicas")                                                     // Deployment, Replicaset
	unstructured.RemoveNestedField(obj.Object, "revision")                                                             // ControllerRevision
	unstructured.RemoveNestedField(obj.Object, "metadata", "annotations", "deployment.kubernetes.io/revision")         // Deployment
	unstructured.RemoveNestedField(obj.Object, "metadata", "annotations", "deployment.kubernetes.io/revision-history") // ReplicaSet
	unstructured.RemoveNestedField(obj.Object, "metadata", "annotations", "deprecated.daemonset.template.generation")  // DaemonSet
	unstructured.RemoveNestedField(obj.Object, "metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration")
	unstructured.RemoveNestedField(obj.Object, "metadata", "annotations", "kapp.k14s.io/original")
	unstructured.RemoveNestedField(obj.Object, "metadata", "selfLink")
	// https://kubernetes.io/docs/concepts/workloads/controllers/deployment/#pod-template-hash-label
	unstructured.RemoveNestedField(obj.Object, "metadata", "labels", "pod-template-hash")                     // Deployment
	unstructured.RemoveNestedField(obj.Object, "spec", "selector", "matchLabels", "pod-template-hash")        // Deployment
	unstructured.RemoveNestedField(obj.Object, "spec", "template", "metadata", "labels", "pod-template-hash") // Deployment
	// https://github.com/kubernetes/kubernetes/issues/47554#issuecomment-522924195
	unstructured.RemoveNestedField(obj.Object, "metadata", "labels", "controller.kubernetes.io/hash") // StatefulSet
	unstructured.RemoveNestedField(obj.Object, "metadata", "labels", "controller-revision-hash")      // DaemonSet

	unstructured.RemoveNestedField(obj.Object, "status")
}

// RolloutStatus returns a map[string]interface{} with 3 keys: done: bool, message, error: string
func (r RenderableObject) RolloutStatus(obj RenderableObject) map[string]interface{} {
	klog.V(5).InfoS("called RolloutStatus", "r", r, "obj", obj)
	groupKind := obj.GetObjectKind().GroupVersionKind().GroupKind()
	statusViewer, err := polymorphichelpers.StatusViewerFor(groupKind)
	if err != nil {
		klog.V(3).ErrorS(err, "cant get RolloutStatus for kind", "r", r, "obj", obj, "groupKind", groupKind)
		return nil
	}
	lastRevision := int64(0)
	message, done, err := statusViewer.Status(&obj, lastRevision)
	errString := ""
	if err != nil {
		klog.V(3).ErrorS(err, "cant get RolloutStatus ", "r", r, "obj", obj)
		errString = err.Error()
	}
	return map[string]interface{}{
		"done":    done,
		"message": strings.TrimSpace(message),
		"error":   strings.TrimSpace(errString),
	}
}

// StatefulSetRollbackTrap detects the kubernetes/kubernetes#67250 StatefulSet RollingUpdate
// recovery trap, documented upstream as "Forced rollback"
// (https://kubernetes.io/docs/concepts/workloads/controllers/statefulset/#forced-rollback): with
// the default OrderedReady Pod management the controller stops its sync at the first Pod that
// isn't Running and Ready and never reaches the phase where it would delete Pods that are off the
// update revision. So a Pod created for an update that never becomes Ready blocks the rollout even
// after spec.template is fixed or reverted -- that specific Pod has to be deleted by hand so it
// gets recreated on the (possibly reverted) target revision.
//
// Closed upstream as working-as-intended: auto-deleting a Pod that may already have run containers
// isn't safe for workloads that own data, so RollingUpdate will never self-heal. The escape hatch
// is instead the opt-in `Recreate` update strategy (KEP-3541, alpha in v1.37 behind the
// StatefulSetRecreateStrategy feature gate), which is excluded here along with OnDelete.
//
// Only OrderedReady is affected: with `podManagementPolicy: Parallel` the sync isn't monotonic, so
// the controller reaches its update phase and deletes the stuck off-revision Pod itself.
//
// Returns nil unless the StatefulSet is an OrderedReady RollingUpdate one with revision status,
// and the Pod its sync is blocked on is one this trap explains -- see
// statefulSetRollbackTrapBlocker. Callers are expected to already be inside a "rollout isn't done"
// gate (e.g. StatefulSet.tmpl checks RolloutStatus first), but this is also correct standalone.
func (r RenderableObject) StatefulSetRollbackTrap() map[string]interface{} {
	if r.LiveQueriesDisabled() {
		return nil
	}
	if strategyType, found, _ := unstructured.NestedString(r.Object, "spec", "updateStrategy", "type"); found && strategyType != "RollingUpdate" {
		return nil
	}
	if policy, found, _ := unstructured.NestedString(r.Object, "spec", "podManagementPolicy"); found && policy != "OrderedReady" {
		return nil
	}
	updateRevision, found, _ := unstructured.NestedString(r.Object, "status", "updateRevision")
	if !found || updateRevision == "" {
		return nil
	}
	replicas, found, _ := unstructured.NestedInt64(r.Object, "spec", "replicas")
	if !found {
		replicas = 1
	}
	startOrdinal, _, _ := unstructured.NestedInt64(r.Object, "spec", "ordinals", "start")
	partition, _, _ := unstructured.NestedInt64(r.Object, "spec", "updateStrategy", "rollingUpdate", "partition")
	matchLabels, _, _ := unstructured.NestedMap(r.Object, "spec", "selector", "matchLabels")

	blocker, blockerRevision, found := statefulSetRollbackTrapBlocker(
		r.KubeGetByLabelsMap(r.Namespace(), "pods", matchLabels),
		statefulSetRollbackTrapParams{
			namePrefix:     r.Name() + "-",
			startOrdinal:   startOrdinal,
			replicas:       replicas,
			partition:      partition,
			updateRevision: updateRevision,
			threshold:      r.engine.cfg.StatefulSetRollbackTrapThreshold,
			now:            time.Now(),
		})
	if !found {
		return nil
	}
	return map[string]interface{}{
		"pod":            blocker,
		"podRevision":    blockerRevision,
		"targetRevision": updateRevision,
	}
}

// statefulSetRollbackTrapParams carries the StatefulSet-level inputs of the trap detection, so the
// decision itself stays a pure function over already-fetched Pods.
type statefulSetRollbackTrapParams struct {
	namePrefix     string
	startOrdinal   int64
	replicas       int64
	partition      int64
	updateRevision string
	threshold      time.Duration
	now            time.Time
}

// statefulSetRollbackTrapBlocker returns the Pod whose unreadiness is trapping the rollout, and its
// revision. It first picks the Pod the controller's OrderedReady sync is stopped at -- the
// lowest-ordinal Pod in the replica range that isn't Ready -- because that's the only Pod deleting
// which can make the rollout progress: any higher-ordinal one gets recreated, but the sync still
// stops at the lower one.
//
// That Pod is only reported when every signal says the trap (rather than something else) explains
// it: it isn't already terminating (the controller is then just waiting out graceful deletion, and
// deleting it again changes nothing), it's within the partition's update range (a Pod below the
// partition gets recreated at the current revision, so deleting it doesn't move the rollout), its
// controller-revision-hash doesn't match status.updateRevision (deliberately not compared against
// status.currentRevision, which collapses back to equal updateRevision once a bad template is
// reverted, even though the already-created stuck Pod still carries the orphaned bad revision), and
// it has been unready long enough to rule out ordinary startup/image-pull latency.
func statefulSetRollbackTrapBlocker(pods []RenderableObject, params statefulSetRollbackTrapParams) (RenderableObject, string, bool) {
	var blocker RenderableObject
	blockerOrdinal := int64(-1)
	var blockerReadyCondition map[string]interface{}
	for _, pod := range pods {
		parsedOrdinal, ok := statefulSetPodOrdinal(params.namePrefix, pod.Name())
		ordinal := int64(parsedOrdinal)
		if !ok || ordinal < params.startOrdinal || ordinal >= params.startOrdinal+params.replicas {
			continue
		}
		if blockerOrdinal >= 0 && ordinal > blockerOrdinal {
			continue
		}
		readyCondition := getMatchingItemInMapList(map[string]interface{}{"type": "Ready"}, pod.StatusConditions())
		if isStatusConditionHealthy(readyCondition) {
			continue
		}
		blocker = pod
		blockerOrdinal = ordinal
		blockerReadyCondition = readyCondition
	}
	if blockerOrdinal < 0 || blockerOrdinal < params.partition {
		return RenderableObject{}, "", false
	}
	if _, terminating, _ := unstructured.NestedString(blocker.Object, "metadata", "deletionTimestamp"); terminating {
		return RenderableObject{}, "", false
	}
	blockerRevision, _ := blocker.Labels()["controller-revision-hash"].(string)
	if blockerRevision == "" || blockerRevision == params.updateRevision {
		return RenderableObject{}, "", false
	}
	unreadySince := statefulSetPodUnreadySince(blocker, blockerReadyCondition)
	if unreadySince.IsZero() || params.now.Sub(unreadySince) < params.threshold {
		return RenderableObject{}, "", false
	}
	return blocker, blockerRevision, true
}

// statefulSetPodOrdinal extracts the ordinal suffix from a StatefulSet Pod name (e.g. "web-2" with
// namePrefix "web-" -> 2, true). Returns false for anything that doesn't match, rather than
// erroring, since template callers must never fail to render on an unexpected Pod name.
func statefulSetPodOrdinal(namePrefix, podName string) (int, bool) {
	if !strings.HasPrefix(podName, namePrefix) {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimPrefix(podName, namePrefix))
	if err != nil {
		return 0, false
	}
	return n, true
}

// statefulSetPodUnreadySince returns when pod became unready: the Ready condition's
// lastTransitionTime when present, otherwise the Pod's creation time (covers a Pod stuck before
// any conditions were ever populated, e.g. unschedulable). Returns the zero Time when neither is
// available.
func statefulSetPodUnreadySince(pod RenderableObject, readyCondition map[string]interface{}) time.Time {
	if lastTransitionTime, ok := readyCondition["lastTransitionTime"].(string); ok && lastTransitionTime != "" {
		if t, err := time.Parse(time.RFC3339, lastTransitionTime); err == nil {
			return t
		}
	}
	return pod.GetCreationTimestamp().Time
}

// KubeGetMutatingWebhookConfigurationsMatchingPod returns all MutatingWebhookConfiguration objects
// whose webhook rules would match pods in the given namespace with the given labels.
func (r RenderableObject) KubeGetMutatingWebhookConfigurationsMatchingPod(namespace string, podLabels map[string]interface{}) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetMutatingWebhookConfigurationsMatchingPod", "r", r, "namespace", namespace, "podLabels", podLabels)
	// List all MutatingWebhookConfigurations across all namespaces
	webhooks := r.KubeGet("", "admissionregistration.k8s.io/v1", "MutatingWebhookConfiguration")
	if len(webhooks) == 0 {
		return
	}
	for _, wh := range webhooks {
		out = append(out, wh)
	}
	return out
}

// KubeGetValidatingWebhookConfigurationsMatchingPod returns all ValidatingWebhookConfiguration objects
// whose webhook rules would match pods in the given namespace with the given labels.
func (r RenderableObject) KubeGetValidatingWebhookConfigurationsMatchingPod(namespace string, podLabels map[string]interface{}) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetValidatingWebhookConfigurationsMatchingPod", "r", r, "namespace", namespace, "podLabels", podLabels)
	// List all ValidatingWebhookConfigurations across all namespaces
	webhooks := r.KubeGet("", "admissionregistration.k8s.io/v1", "ValidatingWebhookConfiguration")
	if len(webhooks) == 0 {
		return
	}
	for _, wh := range webhooks {
		out = append(out, wh)
	}
	return out
}

// KubeGetValidatingAdmissionPoliciesMatchingPod returns all ValidatingAdmissionPolicy objects
// whose matchConstraints would match pods in the given namespace with the given labels.
func (r RenderableObject) KubeGetValidatingAdmissionPoliciesMatchingPod(namespace string, podLabels map[string]interface{}) (out []RenderableObject) {
	out = make([]RenderableObject, 0)
	if r.LiveQueriesDisabled() {
		return
	}
	klog.V(5).InfoS("called KubeGetValidatingAdmissionPoliciesMatchingPod", "r", r, "namespace", namespace, "podLabels", podLabels)
	// List all ValidatingAdmissionPolicies across all namespaces
	policies := r.KubeGet("", "admissionregistration.k8s.io/v1", "ValidatingAdmissionPolicy")
	if len(policies) == 0 {
		return
	}
	for _, policy := range policies {
		out = append(out, policy)
	}
	return out
}
