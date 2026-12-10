# Consul service definitions = gnmic targets (loader: type: consul in mdt-consul.yaml). No secrets.
# One `services` block per device (`services`, not `service`: consul allows a single `service` block per file):
#   name    = the group (consul service name): profile and credential set, config/consul-groups.yaml
#   id      = the gnmic target name (must be unique)
#   address, port = the gNMI endpoint
#   meta    = site and mgmt_ip, which become the event-tags (Splunk Site, mgmt_ip label)
# Apply: podman exec consul consul reload (scripts/gnmic-deploy does it when this file changed).
services {
  name = "gnmi-iosxe"
  id = "ibk-lab-sw98"
  address = "172.24.80.240"
  port = 57400
  meta = {
    site = "ibk-lab"
    mgmt_ip = "172.24.80.240"
  }
}

services {
  name = "gnmi-iosxe"
  id = "ibk-lab-sw99"
  address = "172.24.80.244"
  port = 57400
  meta = {
    site = "ibk-lab"
    mgmt_ip = "172.24.80.244"
  }
}

services {
  name = "gnmi-iosxe"
  id = "ibk-lab-sw03"
  address = "172.24.80.251"
  port = 57400
  meta = {
    site = "ibk-lab"
    mgmt_ip = "172.24.80.251"
  }
}

services {
  name = "gnmi-panos"
  id = "Lab-IBK-PA560-1"
  address = "172.24.88.156"
  port = 9339
  meta = {
    site = "ibk-lab"
    mgmt_ip = "172.24.88.156"
  }
}
