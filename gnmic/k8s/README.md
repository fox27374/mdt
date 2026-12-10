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

NetBox is the default (`loader: type: http` in `gnmic/config/mdt.yaml`). Without NetBox the overlays load targets through
the consul loader (`mdt-consul.yaml`), from Consul service definitions:

- Devices: `gnmic/config/consul/targets.hcl`, one `services` block per device. `name` is the group, `id` the target name,
  `address`/`port` the gNMI endpoint, `meta` the `site` and `mgmt_ip` event-tags.
- Groups: `gnmic/config/consul-groups.yaml`. A group is a consul service name (`gnmi-iosxe`, ...) with its telemetry profile
  (port, subscriptions) and credential set.
- Credentials: `<SET>_USERNAME` and `<SET>_PASSWORD` per set (`SWITCH`, `FW`), the same keys as `gnmic_env`. They go into
  the `gnmic-env` Secret. A new set needs its two keys there.

Enable:

1. Uncomment `# - ../../components/targets-consul` in `overlays/<variant>/kustomization.yaml`. The single overlay also needs
   `# - ../../components/consul` (uncomment both lines). The cluster overlay always has consul.
2. `python3 gnmic/k8s/generate`, then `kubectl apply -k`. The gnmic workload loads `mdt-consul.yaml` instead of `mdt.yaml`.

Change targets: edit `targets.hcl`, run `generate`, `kubectl apply -k`. The `consul-targets` ConfigMap carries a hash, so the
consul pod is rolled and reads the new file. Unlike the old file loader, targets are not edited in place on the cluster.

A site with other credential sets: `python3 gnmic/k8s/generate --groups <file> --out <dir>` writes `mdt-consul.yaml` (cluster)
and `mdt-consul-single.yaml` from a groups file of the same format as `consul-groups.yaml`.

## Exposing :9273 without otel

Without the otel component, nothing else reads gnmic-output. To reach :9273 from outside the cluster, patch `gnmic-output` to `type: NodePort` in your own overlay.

## Regenerate and test

After editing `gnmic/config/`:

```bash
python3 gnmic/k8s/generate          # rewrite the derived files
gnmic/k8s/check                     # generate --check, asserts, config parse, kubectl render
SKIP_KUBECTL=1 gnmic/k8s/check      # same without kubectl
```

Generated files under `overlays/*/files/`, `components/*/files/` and `gnmic/config/mdt-consul.yaml` are committed. Do not edit them.
