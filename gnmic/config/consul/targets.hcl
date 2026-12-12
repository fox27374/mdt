# Consul service definitions = gnmic targets (loader: type: consul in mdt-consul.yaml). No secrets.
# Example devices (RFC 5737 addresses, site1/site2 names): replace with your own, one block per device.
# One `services` block per device (`services`, not `service`: consul allows a single `service` block per file):
#   name    = the group (consul service name): profile and credential set, config/consul-groups.yaml
#   id      = the gnmic target name (must be unique, lowercase: the consul loader does not lowercase it)
#   address, port = the gNMI endpoint
#   meta    = site, which becomes the event-tags site (Splunk Site). Set it by hand: the consul loader has no
#             string functions, so it cannot apply the hostname rule of netbox-targets.tmpl (first dash of the name).
# Apply: podman exec consul consul reload (scripts/gnmic-deploy does it when this file changed).
services {
  name = "gnmi-iosxe"
  id = "site1-sw01"
  address = "192.0.2.11"
  port = 57400
  meta = {
    site = "site1"
  }
}

services {
  name = "gnmi-iosxe"
  id = "site1-sw02"
  address = "192.0.2.12"
  port = 57400
  meta = {
    site = "site1"
  }
}

services {
  name = "gnmi-iosxe"
  id = "site2-sw01"
  address = "192.0.2.21"
  port = 57400
  meta = {
    site = "site2"
  }
}

services {
  name = "gnmi-panos"
  id = "site1-fw01"
  address = "192.0.2.31"
  port = 9339
  meta = {
    site = "site1"
  }
}
