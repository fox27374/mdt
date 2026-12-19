# gnmic on Kubernetes

Kustomize version of the `compose.yaml` stack. Same configs as `gnmic/config/`, copied or derived by `generate`.

Runs Consul, NATS, gnmic collector pods (a Deployment, two by default; clustered, targets split over them through a Consul
lock) and gnmic-output. On one node all pods still run, so a crash of one pod is covered; a node loss is not. The OpenTelemetry collector from
`components/otel` is included by default.

## Prerequisites

- Namespace `mdt` is created by the apply.
- Secrets, created out of band (not in the repo). Same files as compose:

  ```bash
  kubectl -n mdt create secret generic gnmic-env --from-env-file=gnmic/gnmic_env
  kubectl -n mdt create secret generic otel-env --from-env-file=gnmic/otel_env
  ```

  `otel-env` is needed only while the otel component is included. `gnmic-env` keys: see `gnmic/gnmic_env.template`
  (with the NetBox loader: `NETBOX_URL` and `NETBOX_TOKEN`).

## Deploy

```bash
kubectl apply -k gnmic/k8s
```

Two toggles in the `components:` list of `kustomization.yaml`:

- `./components/otel` (on): the OpenTelemetry collector. Remove the line to disable it.
- `# - ./components/targets-consul` (off): targets from Consul service definitions instead of NetBox. Uncomment to enable.
  See [Targets without NetBox](#targets-without-netbox).
- `# - ./components/manager` (off): the manager preview, see [Manager (preview)](#manager-preview). Needs `otel` and `targets-consul` on.
- `# - ./components/gateway-https` and `# - ./components/gateway-passthrough` (off, pick one): Gateway API access to the manager, see [Access from outside](#access-from-outside). Need `manager` on.

`components/consul` is always on.

The gnmic collector count is the `replicas:` block in `kustomization.yaml` (`count: 2`, the default). Change it there, then
`kubectl apply -k gnmic/k8s`. Each pod dials its peers on its pod IP; a restarted pod gets a new name, and its old locks
expire with the Consul session TTL before targets move.

A new pod gets no targets: gnmic does not rebalance on scale-up. To spread targets, run
`kubectl -n mdt rollout restart deploy/gnmic` (all targets reassigned, ~40s gap). Do not use `/api/v1/cluster/rebalance`:
in gnmic 0.50.0 a target it moves off the leader drops out of the leader's config and is lost at the next failover of its
new owner, until the leader restarts.

Upgrading a cluster that still runs the old gnmic StatefulSet: `kubectl apply` does not remove it, so delete it and its
headless Service once: `kubectl -n mdt delete statefulset/gnmic service/gnmic`.

## Resources, probes and PDB

Every container has memory requests and limits, and no CPU limit so telemetry bursts are not throttled. Each one has a
liveness and a readiness probe (TCP for the gnmic pods, HTTP for NATS, Consul and the otel health extension). `gnmic-pdb.yaml` keeps
one gnmic pod up during voluntary disruptions (node drain). The values are starting points, sized for the default
two-collector setup; check them against `kubectl top pod -n mdt` before changing the replica count.

## OpenTelemetry collector

- Included through `components: [./components/otel]` in `kustomization.yaml`. Remove that line to disable it.
- Switches send to the node running the collector: dial-out on `57000/tcp` and syslog on `514/udp` through `hostPort`. Point the switches at that node.
- Alternative: a LoadBalancer Service for those ports (not in the repo; needs a load balancer in the cluster).
- `hostPort` 514 uses the CNI portmap mapping, so the `ip_unprivileged_port_start` sysctl from compose is not needed here. Not verified on the target cluster.

## Targets without NetBox

NetBox is the default (`loader: type: http` in `gnmic/config/mdt.yaml`). Without NetBox gnmic loads targets through
the consul loader (`mdt-consul.yaml`), from Consul service definitions:

- Devices: `gnmic/config/consul/targets.hcl`, one `services` block per device. `name` is the group, `id` the target name,
  `address`/`port` the gNMI endpoint, `meta` the `site` event-tag (set by hand; the NetBox rule does not apply here).
- Groups: `gnmic/config/consul-groups.yaml`. A group is a consul service name (`gnmi-iosxe`, ...) with its telemetry profile
  (port, subscriptions) and credential set.
- Credentials: `<SET>_USERNAME` and `<SET>_PASSWORD` per set (`SWITCH`, `FW`), the same keys as `gnmic_env`. They go into
  the `gnmic-env` Secret. A new set needs its two keys there.

Enable:

1. Uncomment `# - ./components/targets-consul` in `kustomization.yaml`.
2. Put your targets in `components/targets-consul/files/targets.hcl`, then `kubectl apply -k gnmic/k8s`. The gnmic workload loads
   `mdt-consul.yaml` instead of `mdt.yaml`.

Change targets: edit `components/targets-consul/files/targets.hcl`, `kubectl apply -k gnmic/k8s`. The `consul-targets` ConfigMap carries a hash, so the
consul pod is rolled and reads the new file. Unlike the old file loader, targets are not edited in place on the cluster.
New targets are picked up within about 30 s. Removed targets are not: after the consul pod restart gnmic keeps them (and
locks them again). After removing a target, or changing its address or port, also run:

    kubectl -n mdt rollout restart deploy/gnmic

Tested on gnmic 0.50.0. With podman (`scripts/gnmic-deploy`, `consul reload` without a consul restart) removals work in about 1 s.

A site with other credential sets: `python3 gnmic/k8s/generate --groups <file> --out <dir>` writes `mdt-consul.yaml` from a
groups file of the same format as `consul-groups.yaml`.

## Using an existing OpenTelemetry collector

Remove the otel line from `kustomization.yaml`. Then load the add-on `gnmic/config/otel-addon.yaml` into the existing
in-cluster collector, next to its own config (mount it from a ConfigMap, then `otelcol-contrib --config=<own>.yaml --config=otel-addon.yaml`).
The add-on has the gnmic pipelines (scrape, dial-out, syslog, Splunk HEC) with mdt-named components, so it does not clash with the
collector's own. It is generated from `gnmic/config/otel.yaml` by `generate`; do not edit it.

The add-on scrapes `gnmic-output.mdt.svc:9273` by default. Set `MDT_GNMIC_OUTPUT` to point elsewhere. Its dial-out (`57000/tcp`)
and syslog (`9514/udp`) receivers need Services or hostPorts in the collector's pod. Map switch syslog on `514/udp` to `9514/udp`.

The add-on needs only these env vars: `SPLUNK_HEC_TOKEN` and `SPLUNK_HEC_ENDPOINT` (required), and optional
`PAN_TIMEZONE`, `SPLUNK_HEC_INSECURE_SKIP_VERIFY` and `MDT_GNMIC_OUTPUT` (see `gnmic/otel_env.template`).
The site of a dial-out switch is its hostname up to the first dash (`site1-sw01` gives `site1`); a hostname without
a dash gets the site `default`.

## Manager (preview)

The monitor can hold the settings, show a diff of the rendered configs, apply them, keep the last 10 applies and roll
back. Enable `./components/manager` in `kustomization.yaml` (with `otel` and `targets-consul` on), then:

```bash
kubectl apply -k gnmic/k8s
kubectl -n mdt get secret mdt-admin -o jsonpath='{.data.initial-password}' | base64 -d; echo
kubectl -n mdt port-forward svc/monitor 8443:8443
```

Open https://localhost:8443 and log in as `admin` with that password. The monitor creates it at its first start, keeps it
in Secret `mdt-admin` under key `initial-password`, and asks for a new one at the first login. Changing the password
deletes `initial-password`. The certificate is self-signed and created at the first start (Secret
`mdt-tls`); to use your own, replace the Secret with a `kubernetes.io/tls` one and restart the monitor. If the first
password is lost before the first login, read `initial-password` again (it stays until the password is changed); if the
Secret is deleted, restarting the monitor generates a new one.

Scripts can use a Bearer token instead of the login: add a `token` key to Secret `mdt-admin` (without it, Bearer auth is
off), then send `Authorization: Bearer <token>`:

```bash
kubectl -n mdt patch secret mdt-admin --type merge -p "{\"stringData\":{\"token\":\"$(openssl rand -hex 24)\"}}"
TOKEN=$(kubectl -n mdt get secret mdt-admin -o jsonpath='{.data.token}' | base64 -d)
```

Reads and writes need the login or the token; `/api/status` and `/healthz` need none. Without the mdt-admin Secret the
API answers 503.

```bash
curl -sk -H "Authorization: Bearer $TOKEN" https://localhost:8443/api/v1/settings > settings.yaml  # applied settings (YAML)
# edit settings.yaml, then the draft (YAML or JSON body; unknown fields and bad values return 400 with the field names)
curl -sk -X PUT -H "Authorization: Bearer $TOKEN" --data-binary @settings.yaml https://localhost:8443/api/v1/draft
curl -sk -H "Authorization: Bearer $TOKEN" https://localhost:8443/api/v1/diff          # unified diff of the rendered configs
curl -sk -X POST -H "Authorization: Bearer $TOKEN" https://localhost:8443/api/v1/apply
curl -sk -H "Authorization: Bearer $TOKEN" https://localhost:8443/api/v1/history       # last 10 applies, newest first
curl -sk -X POST -H "Authorization: Bearer $TOKEN" https://localhost:8443/api/v1/rollback/3
curl -sk -H "Authorization: Bearer $TOKEN" https://localhost:8443/api/v1/catalog       # subscriptions and platforms
curl -sk -X POST -H "Authorization: Bearer $TOKEN" -H "Content-Type: application/json" \
  -d '{"address":"10.0.0.1","platform":"iosxe","credentials":"SWITCH"}' https://localhost:8443/api/v1/targets/test
```

Apply writes the `mdt-gnmic-config` and `mdt-otel-config` ConfigMaps. Each Deployment carries the hash of the file it
mounts in the pod annotation `mdt/config-hash`; a Deployment whose hash differs is rolled. A failed rollout is retried by
the next apply, or by the monitor start. The draft lives in the monitor's memory: a monitor restart drops it (the applied settings stay).
Collectors are the gnmic pods, found by the label `app=gnmic`.

### Forms in the browser

Open https://localhost:8443/ and log in with Log in in the header. The status pages need no login. The Settings heading
in the left menu then lists the settings pages: subscription profiles, credential sets, sites, targets, NetBox, platform
defaults and the Splunk output settings. "Unsaved changes" appears next to Save draft while
the page differs from the saved draft; the Changes column on the right shows the diff (targets, sites, assignments)
before the rendered configs, with Save draft, Apply and the history with Rollback. A first-run wizard
opens while the history has no admin apply; Skip hides it. The add-on for an existing collector is at
`/api/v1/render/otel-addon.yaml`.

### Target model

The settings have four kinds of objects; the Targets page assigns them to the targets:

- *Subscription profiles*: a name, a platform (IOS-XE, NX-OS, WLC, PAN-OS) and any subset of that platform's catalog
  subscriptions. `<platform>-default` is the catalog default. A profile used by a target or a platform default cannot be
  deleted (the API names the user).
- *Credential sets*: as before. Each platform has a default set (and a default profile) for new targets.
- *Sites*: a name and a description. A target's site is its consul `site` meta and so its `telemetry_site`; a target without
  one keeps the site of its hostname.
- *Targets*: name (lower case host name), address, platform, port (empty: the platform's port, 57400, PAN-OS 9339),
  profile, credential set and site. Test connection runs gNMI Capabilities over TLS with the target's credential set
  and shows the gNMI version and the number of models. The credentials come from `mdt-credentials`, else from
  `gnmic-env` (read only, the same keys `<SET>_USERNAME` and `<SET>_PASSWORD`).

The Targets page has one row per target with its profile (of its platform), credential set and site, filters by platform,
site and source, a search box, and a bulk bar for the selected rows. A profile of another platform is skipped in the bulk assignment.

Every change goes into the draft; Apply deploys it. The API takes the whole draft, so the menus are the draft's JSON
(`GET`/`PUT /api/v1/draft?format=json`): `subscription-profiles`, `platform-defaults`, `sites`, `targets`.

Each (subscription profile, credential set) pair used by a target or a platform default is one gnmic consul service.
The default profile with the platform's default set keeps its name `gnmi-<platform>`; any other pair is
`gnmi-<profile>--<set in lower case>`. A new pair adds a service to `mdt-consul.yaml` and restarts gnmic. Retagging a
target to a pair already in use restarts nothing.

### NetBox

The manager imports the monitored devices from NetBox, the same selection the gnmic template used
(`gnmic/config/netbox-targets.tmpl`): devices matching the filter (default `tag=monitoring&status=active`) with a primary
IPv4 address and a `telemetry_profile` (IOS-XE, NX-OS, WLC or PAN-OS). The name is the device name in lower case. The
site is the device's `telemetry_site`; without one the hostname rule applies. The NetBox site object is not used.
Devices without an address or a known profile are skipped and counted.

On the NetBox tab: enabled, URL, skip-verify (on by default: NetBox often has an internal certificate; turn it off once
it matches the host), the filter, and the API token. The token is write-only: it is stored in Secret `mdt-netbox`
(key `NETBOX_TOKEN`), and the Secret `gnmic-env` value is used when that one is empty. The API answers only whether it
is set (`GET /api/v1/netbox/token`). Enabled, URL, skip-verify and the filter take effect with Apply; the token takes
effect at once.

The import runs every 5 minutes and on Sync now (`POST /api/v1/netbox/sync`). The last result is kept in ConfigMap
`mdt-netbox-targets`. A failed fetch keeps the devices of the last good import and shows the error; the status view
component `netbox` shows "N devices, M skipped, last sync <time>" or the error. Adding or removing a device in NetBox needs
no Apply. A device's profile, credential set and site are set on the Targets page (saved as `netbox-assignments` in the
settings and applied with Apply); without an assignment it gets its platform's default profile and credential set.

A NetBox device whose name a manual target also has is left out: the manual target wins, and the Targets tab warns.
Do not keep a `targets.hcl` entry for a device that NetBox also provides. The manager does not overwrite a consul
registration it does not manage (no `managed-by=mdt` meta), so such a device is reported as an error in the `targets`
component.

### Consul registrations

The manager registers the applied targets, the manual ones and the NetBox devices, in consul through the agent API (`CONSUL_ADDR`, default
`http://consul:8500`): service name = the target's gnmic service, id = the target name, meta `managed-by=mdt` and
`site`. It does this every 60 s and right after each Apply or Rollback, and removes the registrations of targets the
settings no longer have. The status view shows the result as component `targets` ("N registered, M errors").

It touches only services with `managed-by=mdt`. Registrations in `components/targets-consul/files/targets.hcl` have no
such meta and stay as they are; an `id` that is used by one of them is reported as an error and not overwritten. Keep a
target in one of the two places only.

Credentials and the HEC token are write-only. The forms store them in the Secrets `mdt-credentials` (per set
`<PREFIX>_USERNAME` and `<PREFIX>_PASSWORD`) and `mdt-otel` (`SPLUNK_HEC_TOKEN`). The gnmic and otel-collector pods read
these Secrets after `gnmic-env` and `otel-env`, so a key in both is taken from the manager Secret. A write takes effect
with the next Apply, which restarts gnmic (credentials) or the otel-collector (token); the diff lists the pending change
by set name, and the history records it without the value. The monitor never returns or logs a value: the API answers
only whether a set has its values.

### Access from outside

The manager Service stays `ClusterIP`. To reach it from outside the cluster, use a Gateway API implementation (Envoy
Gateway, Istio, Cilium, ...) with a `Gateway` that you create, and one of two optional components. Both need
`components/manager` on:

- `components/gateway-https` (recommended): an `HTTPRoute` to the manager and a `BackendTLSPolicy`. TLS ends at the
  Gateway with your certificate (its HTTPS listener, `certificateRefs`); the Gateway re-encrypts to the monitor and checks
  its certificate against ConfigMap `mdt-tls-ca`, which the manager writes. Hostnames are optional.
- `components/gateway-passthrough`: a `TLSRoute`. The Gateway passes the TLS connection through, so the browser sees the
  manager's own self-signed certificate. Use it when the Gateway has no certificate. It needs a hostname (`mdt.example.com`
  by default) because the Gateway routes on SNI.

Edit the Gateway name, namespace and hostname at the top of `components/<name>/gateway.yaml` (or `tlsroute.yaml`). Enable
one component in `kustomization.yaml`, not both, then `kubectl apply -k gnmic/k8s`. For `gateway-https` with a CA-issued
certificate in `mdt-tls`, replace ConfigMap `mdt-tls-ca` with your CA (the manager does not overwrite a ConfigMap it did
not write), or point `caCertificateRefs` at your own ConfigMap.

Example Gateway with an HTTPS listener (for `gateway-https`) and a TLS passthrough listener (for `gateway-passthrough`;
use one or both). Adjust the class name, the hostnames and the Secret:

```yaml
apiVersion: gateway.networking.k8s.io/v1
kind: Gateway
metadata:
  name: mdt-gateway
  namespace: mdt
spec:
  gatewayClassName: <your-class>
  listeners:
    - name: https
      protocol: HTTPS
      port: 443
      hostname: mdt.example.com
      tls:
        mode: Terminate
        certificateRefs:
          - name: mdt-gateway-cert          # kubernetes.io/tls Secret with your certificate
    - name: tls-passthrough
      protocol: TLS
      port: 8443
      hostname: mdt.example.com
      tls:
        mode: Passthrough
```

The Gateway needs a `Gateway`-capable controller in the cluster and its own address; the manager does not create either.
The routes attach with `parentRefs` to `mdt-gateway` in `mdt` (add `sectionName` to pick a listener). The components are not
tested on a live Gateway API installation yet; `gnmic/k8s/check` only renders them.

## Regenerate and test

After editing `gnmic/config/`:

```bash
python3 gnmic/k8s/generate          # rewrite the derived files
gnmic/k8s/check                     # generate --check, asserts, config parse, kubectl render
SKIP_KUBECTL=1 gnmic/k8s/check      # same without kubectl
```

Generated files under `files/`, `components/*/files/` and `gnmic/config/mdt-consul.yaml` are committed. Do not edit them.
