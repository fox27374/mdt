# gnmic on Kubernetes

Kustomize version of the `compose.yaml` stack. Same configs as `gnmic/config/`, copied or derived by `generate`.

## Variants

| Variant | What runs | Pick when |
|---------|-----------|-----------|
| `overlays/single` | One gnmic Deployment (`subscribe`) with a Prometheus output on :9273. No Consul, no NATS. | Few devices, single-node cluster. |
| `overlays/cluster` | Consul, NATS, two gnmic StatefulSet pods (clustered, targets split over them through a Consul lock), gnmic-output. | Many devices, or you want a pod crash to be survived. On one node both pods still run, so a crash of one pod is covered; a node loss is not. |

Both variants include the OpenTelemetry collector from `components/otel`.

## Prerequisites

- Namespace `mdt` is created by the apply.
- Secrets, created out of band (not in the repo). Same files as compose:

  ```bash
  kubectl -n mdt create secret generic gnmic-env --from-env-file=gnmic/gnmic_env
  kubectl -n mdt create secret generic otel-env --from-env-file=gnmic/otel_env
  ```

  `otel-env` is needed only while the otel component is included.

## Deploy

```bash
kubectl apply -k gnmic/k8s/overlays/cluster   # or overlays/single
```

## OpenTelemetry collector

- Included through `components: [../../components/otel]` in each overlay. Remove that line to disable it.
- Switches send to the node running the collector: dial-out on `57000/tcp` and syslog on `514/udp` through `hostPort`. Point the switches at that node.
- Alternative: a LoadBalancer Service for those ports (not in the repo; needs a load balancer in the cluster).
- `hostPort` 514 uses the CNI portmap mapping, so the `ip_unprivileged_port_start` sysctl from compose is not needed here. Not verified on the target cluster.

## Targets without NetBox

The overlays load targets from NetBox (`loader: type: http` in `gnmic/config/mdt.yaml`). A site without NetBox uses the `components/targets-file` component: gnmic's file loader reads `/app/config/targets.yaml` every 30s, from the `gnmic-config` ConfigMap.

The target list is shared with compose: edit `gnmic/config/targets.yaml`, then run `python3 gnmic/k8s/generate`, which copies it to `components/targets-file/files/targets.yaml`. `--check` fails while the copy is stale. Credentials are not set in the list yet, and `${VAR}` is not expanded there.

1. Enable it: uncomment `# - ../../components/targets-file` in `overlays/<variant>/kustomization.yaml`, then `kubectl apply -k`. The gnmic workload then loads `mdt-file.yaml` (the NetBox loader replaced by the file loader) instead of `mdt.yaml`.
2. Per-site list without touching the shared file: a local overlay with its own `targets.yaml` (the component must still be enabled in the overlay it builds on):

   ```yaml
   apiVersion: kustomize.config.k8s.io/v1beta1
   kind: Kustomization
   resources:
     - ../../gnmic/k8s/overlays/single   # path to the overlay in this repo
   configMapGenerator:
     - name: gnmic-config
       behavior: merge
       files:
         - targets.yaml
   ```

   kustomize resolves `resources` inside the repo root, so keep that overlay in the repo (for example `gnmic/k8s/sites/<site>`) or point it at a git URL.
3. Reload: gnmic rereads the file every 30s and adds or removes targets. A ConfigMap change reaches the pod in about a minute (kubelet sync). Edit the live ConfigMap in place (its name carries a hash, see `kubectl -n mdt get cm`) and it propagates without a restart. A `kubectl apply -k` with changed content creates a new hashed ConfigMap and rolls the pod, and the next apply overwrites an in-place edit.

## Exposing :9273 without otel

Without the otel component, nothing else reads gnmic-output. To reach :9273 from outside the cluster, patch `gnmic-output` to `type: NodePort` in your own overlay.

## Regenerate and test

After editing `gnmic/config/`:

```bash
python3 gnmic/k8s/generate          # rewrite the derived files
gnmic/k8s/check                     # generate --check, asserts, config parse, kubectl render
SKIP_KUBECTL=1 gnmic/k8s/check      # same without kubectl
```

Generated files under `overlays/*/files/` and `components/otel/files/` are committed. Do not edit them.
