# Changelog

Format loosely follows [Keep a Changelog](https://keepachangelog.com/en/1.1.0/). This project doesn't
otherwise track a change log for every release (GitHub's auto-generated release notes cover the general
case) — this file exists specifically to carry the **"Breaking template API changes"** section described
in [TEMPLATE-API.md § Versioning policy](TEMPLATE-API.md#versioning-policy).

A PR that breaks a name documented in [TEMPLATE-API.md](TEMPLATE-API.md) (removes/renames a stable
`{{define}}` block or FuncMap function, changes a documented `dict` argument's meaning, or changes a
`RenderableObject` method's signature or return shape) must add an entry here, under `[Unreleased]`,
describing what changed and how a `~/.kubectl-status/templates/*.tmpl` override should adapt. A change
that only adds a new stable name doesn't need an entry (though it's welcome to have one). Everything
outside the documented stable surface — internal template helpers, unexported Go functions — can change
without an entry here.

## [v0.7.32] - 2026-12-23

### Added
- New template helpers: `hasIngress`, `hasEgress`, `hasString`
- New FuncMap functions: `ciliumRuleSpecs`, `ciliumPolicyDirectionsForTemplate`

### Changed
- Updated TEMPLATE-API.md to document new stable names and summary templates

## [v0.7.31] - 2026-12-14

### Added

- Shared `psa-context` template partial (documented in [TEMPLATE-API.md](TEMPLATE-API.md)) rendering
  Pod Security Admission context for `Namespace`, `Pod` and the pod-template workloads
  (`Deployment`, `StatefulSet`, `DaemonSet`, `ReplicaSet`, `Job`, `CronJob`): the target namespace's
  enforce/warn/audit levels and versions, a hedged hint when the namespace is `kube-system` (the one
  namespace the documented cluster-level PSA example exempts; the real `AdmissionConfiguration` is a
  static kube-apiserver file and cannot be read via the API), and a "may match a static PSA exemption"
  hint whenever the Pod spec sets `runtimeClassName`. (#823)

### Changed

- A Pod's namespace PSA line now shows all three levels and versions via `psa-context` (previously
  enforce-only, as `Namespace PSA: <level>`), rendered as `namespace PSA (for its pods): enforces …` —
  enforce acts on the Pods a workload's controller creates, not on the workload itself; workloads show
  the same proactive PSA context. The `kube-system` commonly-exempt hint now renders independently of
  namespace labels (PSA evaluates exemptions first), and the no-labels fallback is worded "no PSA level
  labels set" so version-only namespaces never render a false claim. Rendered output only — no documented
  template name was removed or changed, so this is not a breaking template API change. (#823)

## [v0.7.24] - 2026-08-11

### Breaking template API changes

- `callerNamespace` on `Deployment.summary`, `StatefulSet.summary`, `DaemonSet.summary`,
  `ReplicaSet.summary`, `Job.summary`, `Ingress.summary`, `Service.summary`,
  `PodDisruptionBudget.summary`, `HorizontalPodAutoscaler.summary`,
  `VerticalPodAutoscaler.summary`, and
  `HTTPRoute.summary`/`GRPCRoute.summary`/`TCPRoute.summary`/`UDPRoute.summary`/`TLSRoute.summary`
  was previously accepted but silently ignored (documented as "unused, kept for the uniform
  contract"); it is now honored the same way every other `"<Kind>.summary"` template already
  honors it — passed through to `resource_ref` so the object's own namespace is dropped from the
  one-line summary only when it equals `callerNamespace`. A `~/.kubectl-status/templates/*.tmpl`
  override of any of these `.summary` names that relied on the namespace always being omitted
  should pass its own namespace as `callerNamespace` explicitly if it wants that behavior back.
