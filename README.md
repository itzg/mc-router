[![GitHub issues](https://img.shields.io/github/issues/itzg/mc-router.svg)](https://github.com/itzg/mc-router/issues)
[![Docker Pulls](https://img.shields.io/docker/pulls/itzg/mc-router.svg)](https://cloud.docker.com/u/itzg/repository/docker/itzg/mc-router)
[![test](https://github.com/itzg/mc-router/actions/workflows/test.yml/badge.svg)](https://github.com/itzg/mc-router/actions/workflows/test.yml)
[![GitHub release](https://img.shields.io/github/release/itzg/mc-router.svg)](https://github.com/itzg/mc-router/releases)
[![Discord](https://img.shields.io/discord/660567679458869252?label=discord)](https://discord.gg/JK2v3rJ9ec)
[![Buy me a coffee](https://img.shields.io/badge/Donate-Buy%20me%20a%20coffee-orange.svg)](https://www.buymeacoffee.com/itzg)

Routes Minecraft Java Edition client connections to backend servers based upon the requested server address. This is quite helpful for home network deployments where any number of Minecraft servers can be multiplexed onto a single, public IP address and standard Minecraft port. It works great with [itzg/minecraft-server](https://github.com/itzg/docker-minecraft-server), but can be used with any Minecraft server. Stand-alone binaries are also published for Linux, Mac, and Windows if not wanting to use containers at all.

## Features

- Dynamic auto-discovery of backend servers in Kubernetes and Docker which allows for "zero-config" mapping of your Minecraft server hostnames to backend servers protected behind mc-router.
- Minimizes unwanted intrusions by disallowing Minecraft port scanners that are not specifying a mapped server hostname.
- Rate limits incoming connections to reduce DDoS attacks.
- Can be configured to allow/deny IP addresses or ranges
- Includes a webhook integration for notifying other systems when a player connects and disconnects from a server.
- Can auto-scale (between zero and one) backend servers deployed as Kubernetes StatefulSets
- or start and stop backend servers running as docker containers.
- Built-in ngrok integration where mc-router acts as an agent
- Exports/exposes metrics for various Prometheus and InfluxDB. If enabled, includes [login metrics per server](#metrics).

## Overview

```mermaid
flowchart TD
    subgraph Clients["Minecraft Java Clients (Default Port 25565)"]
        C1(["survival.example.com"])
        C2(["creative.example.com"])
        C3(["lobby.example.com"])
    end

    subgraph Gateway["Single Public IP / Gateway"]
        MCR[["mc-router :25565\nInspects Handshake Hostname"]]
    end

    subgraph Backends["Backend Minecraft Servers"]
        subgraph Containerized["Containerized Environments"]
            DOCKER["Docker Containers (itzg/minecraft-server)\nAuto-discovered via labels • Wake on demand"]
            K8S["Kubernetes StatefulSets\nAuto-discovered via annotations • Scale to zero (0 ↔ 1)"]
        end

        subgraph NonContainerized["Non-Containerized Environments"]
            STANDALONE["Bare Metal, VMs & Dedicated Hosts\nStatic / API routing • Webhook auto-scaling"]
        end
    end

    C1 --> MCR
    C2 --> MCR
    C3 --> MCR

    MCR -->|"Routes: survival"| DOCKER
    MCR -->|"Routes: creative"| K8S
    MCR -->|"Routes: lobby"| STANDALONE
```

Service discovery and scaling:

```mermaid
flowchart LR
    MCR[["mc-router"]]

    subgraph Kubernetes
        K8S_SVC["Service\nexternalServerName annotation"]
        K8S_SS["StatefulSet"]
    end

    subgraph Docker
        DOCKER_CONTAINER["Container\nmc-router.host label"]
    end

    subgraph Swarm["Docker Swarm"]
        SWARM_SERVICE["Service\nmc-router.host label"]
    end

    K8S_SVC -->|"Discovers route"| MCR
    MCR <-->|"Wake / idle scale-down\nreplicas 0 ↔ 1"| K8S_SS
    DOCKER_CONTAINER -->|"Discovers route"| MCR
    MCR <-->|"Start / stop on demand"| DOCKER_CONTAINER
    SWARM_SERVICE -->|"Discovers route"| MCR
    MCR <-->|"Wake / idle scale-down\nreplicas 0 ↔ 1"| SWARM_SERVICE
```

Optional integrations can also be enabled:

```mermaid
flowchart LR
    MCR[["mc-router"]]
    API_CLIENT["API Client"]
    API["REST API"]
    WEBHOOK["Webhook Receiver"]
    SCALER["Webhook Scaler"]
    PROM["Prometheus"]

    MCR -.->|"Connection events"| WEBHOOK
    MCR -.->|"Scale requests"| SCALER
    PROM -.->|"Scrapes metrics"| MCR
    API_CLIENT -.->|"REST API requests"| API
    API <-->|"Hosted by mc-router"| MCR
```


## Usage

```text
  -api-allowed-origins value
        Comma delimited list of origins allowed to use the API (env API_ALLOWED_ORIGINS)
  -api-binding host:port
        The host:port bound for servicing API requests (env API_BINDING)
  -api-key string
        A key used for authenticating with the API (env API_KEY)
  -auto-scale-allow-deny string
    	Path to config for server allowlists and denylists. If a global/server entry is specified, only players allowed to connect to the server will be able to trigger a scale up when -auto-scale-up is enabled or cancel active down scalers when -auto-scale-down is enabled (env AUTO_SCALE_ALLOW_DENY)
  -auto-scale-allow-deny-watch
        Watch for changes to the allow/deny config file (env AUTO_SCALE_ALLOW_DENY_WATCH)
  -auto-scale-asleep-motd string
    	MOTD to display when auto-scaled down servers are accessed; if empty, no status will be served (env AUTO_SCALE_ASLEEP_MOTD)
  -auto-scale-down
    	Scale to zero after idle. For Kubernetes, decreases StatefulSet replicas from 1 to 0. For Docker, gracefully stops the container when there are no connections (env AUTO_SCALE_DOWN)
  -auto-scale-down-after duration
    	Server scale down delay after there are no connections (env AUTO_SCALE_DOWN_AFTER) (default 10m0s)
  -auto-scale-status-resets-down-timer
        Reset the scale down timer when status requests are proxied; by default only player login connections reset it (env AUTO_SCALE_STATUS_RESETS_DOWN_TIMER)
  -auto-scale-loading-motd string
    	MOTD to display while auto-scaled Docker servers are waking up; if empty, asleep status will be served (env AUTO_SCALE_LOADING_MOTD)
  -auto-scale-up
    	Scale from zero on access. For Kubernetes, increases StatefulSet replicas from 0 to 1. For Docker, starts or unpauses the container when accessed (env AUTO_SCALE_UP)
  -auto-scale-wake-hold duration
    	If set along with -auto-scale-wake-kick-message, the login of a 1.13 or newer client to a scaled-down or still waking server is held for up to this long and relayed once the server is ready, while login plugin requests keep the client from timing out. Older clients, and held ones when the time is up, are disconnected with the wake kick message (env AUTO_SCALE_WAKE_HOLD)
  -auto-scale-wake-kick-message string
    	If set, a player logging in to a scaled-down or still waking server is immediately disconnected with this message while the server keeps waking up, instead of holding the login until the server is ready (the Java client gives up after about 30 seconds) (env AUTO_SCALE_WAKE_KICK_MESSAGE)
  -auto-scale-webhook-headers value
    	Zero or more 'key=value' headers added to scaler webhook requests, e.g. for authentication tokens (env AUTO_SCALE_WEBHOOK_HEADERS)
  -auto-scale-webhook-timeout duration
    	Timeout for each scaler webhook request (env AUTO_SCALE_WEBHOOK_TIMEOUT) (default 30s)
  -auto-scale-webhook-url string
    	If set, statically-configured backends are scaled up on access and down after idle by POSTing to this URL (env AUTO_SCALE_WEBHOOK_URL)
  -auto-scale-webhook-wake-timeout duration
    	Maximum time to wait for the backend to become reachable after a scale-up webhook (env AUTO_SCALE_WEBHOOK_WAKE_TIMEOUT) (default 1m0s)
  -backend-dial-timeout duration
    	Timeout for establishing the TCP connection to a backend. Bounds how long a dial to a scaled-to-zero server's Service (no endpoints) waits before the auto-scale asleep MOTD / scale-up fallback is served; operators with fast on-cluster backends can lower it so that fallback fires sooner (env BACKEND_DIAL_TIMEOUT) (default 2s)
  -clients-allow-deny string
        Path to config for client IP allowlists and denylists, either JSON or a newline-delimited denied address list (env CLIENTS_ALLOW_DENY)
  -clients-allow-deny-watch
        Watch for changes to the client IP allow/deny config file (env CLIENTS_ALLOW_DENY_WATCH)
  -clients-to-allow value
    	Zero or more client IP addresses or CIDRs to allow. Takes precedence over deny. (env CLIENTS_TO_ALLOW)
  -clients-to-deny value
    	Zero or more client IP addresses or CIDRs to deny. Ignored if any configured to allow (env CLIENTS_TO_DENY)
  -connection-rate-limit int
    	Max number of connections to allow per second (env CONNECTION_RATE_LIMIT) (default 1)
  -cpu-profile string
    	Enables CPU profiling and writes to given path (env CPU_PROFILE)
  -debug
    	Enable debug logs (env DEBUG)
  -default string
    	host:port of a default Minecraft server to use when mapping not found (env DEFAULT)
  -docker-api-version string
    	Instead of auto-negotiating, use specific Docker API version (env DOCKER_API_VERSION)
  -docker-network string
    	Default network for Docker containers attached to more than one network, matched like the mc-router.network label, which takes precedence (env DOCKER_NETWORK)
  -docker-refresh-interval duration
    	Deprecated and ignored: Docker discovery is now event-driven (env DOCKER_REFRESH_INTERVAL)
  -docker-socket string
    	Path to Docker socket to use (env DOCKER_SOCKET)
  -docker-timeout duration
    	Timeout (as duration) for the Docker integrations (env DOCKER_TIMEOUT)
  -dynamic-proxy-protocol
    	Accept connections with or without PROXY protocol. When a connection supplies a PROXY header, it is forwarded to the backend. Cannot be combined with -receive-proxy-protocol or -use-proxy-protocol (env DYNAMIC_PROXY_PROTOCOL)
  -in-docker
    	Use Docker service discovery (env IN_DOCKER)
  -in-docker-swarm
    	Use Docker Swarm service discovery (env IN_DOCKER_SWARM)
  -in-kube-cluster
    	Use in-cluster Kubernetes config (env IN_KUBE_CLUSTER)
  -kube-config string
    	The path to a Kubernetes configuration file (env KUBE_CONFIG)
  -kube-namespace string
    	The namespace to watch or blank for all, which is the default (env KUBE_NAMESPACE)
  -log-file string
    	Also append logs to this file, for tools such as fail2ban (env LOG_FILE)
  -log-level value
    	Set a specific log filtering level, such as debug, info, warn, error
    	Ignored when --debug or --trace is used (env LOG_LEVEL) (default info)
  -mapping value
    	Comma or newline delimited or repeated mappings of externalHostname=host:port (env MAPPING)
  -metrics-backend string
    	Backend to use for metrics exposure/publishing: discard,expvar,influxdb,prometheus (env METRICS_BACKEND) (default "discard")
  -metrics-backend-config-influxdb-addr string
    	 (env METRICS_BACKEND_CONFIG_INFLUXDB_ADDR)
  -metrics-backend-config-influxdb-database string
    	 (env METRICS_BACKEND_CONFIG_INFLUXDB_DATABASE)
  -metrics-backend-config-influxdb-interval duration
    	 (env METRICS_BACKEND_CONFIG_INFLUXDB_INTERVAL) (default 1m0s)
  -metrics-backend-config-influxdb-password string
    	 (env METRICS_BACKEND_CONFIG_INFLUXDB_PASSWORD)
  -metrics-backend-config-influxdb-retention-policy string
    	 (env METRICS_BACKEND_CONFIG_INFLUXDB_RETENTION_POLICY)
  -metrics-backend-config-influxdb-tags value
    	any extra tags to be included with all reported metrics (env METRICS_BACKEND_CONFIG_INFLUXDB_TAGS)
  -metrics-backend-config-influxdb-username string
    	 (env METRICS_BACKEND_CONFIG_INFLUXDB_USERNAME)
  -metrics-rate-limit-period duration
    	The period at which the rate limit bucket's metrics are set: 0 to disable (default 1s) (env METRICS_RATE_LIMIT_PERIOD) (default 1s)
  -nat64-prefixes value
    	Comma delimited list of NAT64 prefixes, such as 64:ff9b::/96. For a client address within a prefix, the embedded IPv4 address is used for client filtering, logging, webhooks, and PROXY protocol (env NAT64_PREFIXES)
  -ngrok-remote-addr string
    	If set, the TCP address to request for this edge (env NGROK_REMOTE_ADDR)
  -ngrok-token string
    	If set, an ngrok tunnel will be established. It is HIGHLY recommended to pass as an environment variable. (env NGROK_TOKEN)
  -port port
    	The port bound to listen for Minecraft client connections (env PORT) (default 25565)
  -receive-proxy-protocol
    	Receive PROXY protocol from backend servers, by default trusts every proxy header that it receives, combine with -trusted-proxies to specify a list of trusted proxies (env RECEIVE_PROXY_PROTOCOL)
  -record-logins
    	Log and generate metrics on player logins. Metrics only supported with influxdb or prometheus backend (env RECORD_LOGINS)
  -routes-config path
    	Name or full path to routes config file (env ROUTES_CONFIG)
  -routes-config-watch
    	Watch for config file changes (env ROUTES_CONFIG_WATCH)
  -simplify-srv
    	Simplify fully qualified SRV records for mapping (env SIMPLIFY_SRV)
  -trace
    	Enable trace logs (env TRACE)
  -trusted-proxies value
    	Comma delimited list of CIDR notation IP blocks to trust when receiving PROXY protocol (env TRUSTED_PROXIES)
  -use-proxy-protocol
    	Send PROXY protocol to backend servers (env USE_PROXY_PROTOCOL)
  -version
    	Output version and exit (env VERSION)
  -webhook-events value
    	Comma delimited list of events to send to the webhook. Valid values are connect, disconnect, route-added, route-removed, default-route-set, default-route-removed (env WEBHOOK_EVENTS) (default connect,disconnect)
  -webhook-headers value
    	Zero or more 'key=value' headers added to webhook requests, e.g. for authentication tokens (env WEBHOOK_HEADERS)
  -webhook-require-user
    	Indicates if the webhook will only be called if a user is connecting rather than just server list/ping (env WEBHOOK_REQUIRE_USER)
  -webhook-timeout duration
    	Timeout for each connection status notification request (env WEBHOOK_TIMEOUT) (default 30s)
  -webhook-url string
    	If set, a POST request that contains connection status notifications will be sent to this HTTP address (env WEBHOOK_URL)
```

## PROXY Protocol

mc-router can pass the real client IP address through to backend servers using the [PROXY protocol](https://www.haproxy.org/download/2.4/doc/proxy-protocol.txt). Without it, backend servers see every connection as coming from mc-router itself, which breaks IP-based banning, allow-listing, and similar protections. Three mutually exclusive modes are available, each with a matching environment variable:

- `-use-proxy-protocol` (`USE_PROXY_PROTOCOL`): prepend a PROXY protocol v2 header carrying the real client address to the connection opened towards the backend. This is the common choice when mc-router fronts Minecraft servers directly.
- `-receive-proxy-protocol` (`RECEIVE_PROXY_PROTOCOL`): expect and consume a PROXY header sent by an upstream proxy or load balancer, so that mc-router itself sees the real client address. The header is not forwarded to the backend. By default, every received header is trusted; pass `-trusted-proxies` (`TRUSTED_PROXIES`), a comma-delimited list of CIDR blocks, to only honor headers sent from those upstream addresses.
- `-dynamic-proxy-protocol` (`DYNAMIC_PROXY_PROTOCOL`): accept connections with or without a PROXY header. When a trusted upstream supplies a header, it is forwarded to the backend. Cannot be combined with either of the other two flags.

### Per-route overrides

Routes loaded from the routes config file can override the global outbound PROXY behavior with `proxy-protocol`:

```json
{
  "default-server": {"backend": "vanilla:25565", "proxy-protocol": false},
  "mappings": {
    "modded.example.com": {"backend": "modded:25565", "proxy-protocol": false},
    "paper.example.com": {"backend": "paper:25565", "proxy-protocol": true},
    "legacy.example.com": "legacy:25565"
  }
}
```

- `true` generates a PROXY v2 header, even when the global send option is disabled.
- `false` sends no PROXY header, including headers that dynamic mode would otherwise forward.
- Omitted or `null` inherits the global behavior. Existing string mappings keep this behavior.

In dynamic mode, `true` generates a new v2 header using the accepted connection's addresses instead of forwarding the supplied header. Upstream header reception and trust rules still apply. A named route without an override inherits the global settings; the default route's override applies only when the default route handles the connection.

The REST API accepts the equivalent camelCase field `proxyProtocol` on `POST /routes` and `POST /defaultRoute`, for example:

```json
{"serverAddress":"modded.example.com","backend":"modded:25565","proxyProtocol":false}
```

For `POST /defaultRoute`, omit `serverAddress`. `GET /routes` includes `proxyProtocol` only when explicitly configured. Posting a route with the field omitted or `null` clears its override. API changes saved to the routes file preserve explicit `true` and `false` values. CLI mappings continue to use the global behavior.

Discovery supports the same override using:

- Docker containers and Swarm services: label `mc-router.proxyProtocol`, for example `"mc-router.proxyProtocol": "false"`.
- Kubernetes Services: annotation `mc-router.itzg.me/proxyProtocol`, for example `"mc-router.itzg.me/proxyProtocol": "true"`.

These settings apply to every route registered for the container or service, including its default route. Use quoted `"true"` or `"false"` values in YAML. Removing the label or annotation restores inheritance. Invalid values produce a warning and inherit the global behavior. Values are trimmed and parsed with Go's `strconv.ParseBool`, so `False` is valid but `yes` is not.

The routes file uses `proxy-protocol`; the API, Docker/Swarm label, and Kubernetes annotation use camelCase `proxyProtocol`.

### Accepting PROXY protocol on the backend

Backend servers must be configured to expect the header, otherwise the leading bytes are read as garbage and the connection fails. The setup differs per server "flavor":

- BungeeCord / Waterfall: set `proxy_protocol: true` on the listener in `config.yml`
- Velocity: set `haproxy-protocol = true` under `[advanced]` in `velocity.toml`
- Paper: set `proxies.proxy-protocol: true` in `config/paper-global.yml`, and keep `prevent-proxy-connections` set to `false` in `server.properties`
- Servers without built-in support, such as Spigot: use a plugin such as SpigotProxy, or [FabricProxy-Lite](https://modrinth.com/mod/fabricproxy-lite) for Fabric

> [!IMPORTANT]
> Only accept PROXY protocol on ports that are not directly reachable by untrusted clients: any client able to open a raw TCP connection can forge a header. When receiving with `-receive-proxy-protocol` or `-dynamic-proxy-protocol`, restrict trust with `-trusted-proxies`.

### Clients connecting through NAT64

If mc-router has only an IPv6 address, IPv4 clients can reach it through a NAT64 translator such as Jool or TAYGA. The translator embeds the client's IPv4 address in the IPv6 source address of the connection. To recover the IPv4 address, pass the translator's prefix to `-nat64-prefixes` (`NAT64_PREFIXES`), for example `64:ff9b::/96`. To pass several prefixes, separate them with commas.

The prefix length must match the translator's configuration, because the length sets where the IPv4 address sits in the IPv6 address. mc-router accepts the lengths that [RFC 6052](https://www.rfc-editor.org/rfc/rfc6052) defines: /32, /40, /48, /56, /64, and /96.

> [!IMPORTANT]
> List only prefixes that route exclusively to your translator. A host that connects from an address in a listed prefix can claim any IPv4 address, and so can bypass `-clients-to-deny`, the client allow/deny config file, and IP bans on the backend.

mc-router uses the recovered address for `-clients-to-allow`, `-clients-to-deny`, the `-clients-allow-deny` config file, logs, and webhooks. Native IPv6 clients are unaffected. `-trusted-proxies` still matches the IPv6 address of the connection, so list the IPv6 address of a proxy that connects through the translator.

To send the recovered address to the backend, use `-use-proxy-protocol`. The recovered address becomes the source address of the PROXY header, so IP bans and allow lists work on the backend. A PROXY header uses one address family for both addresses, so mc-router sends the destination as `0.0.0.0` with the original port. For example, the client `[64:ff9b::c000:221]:54321` reaches the backend with source `192.0.2.33:54321` and destination `0.0.0.0:25565`.

With `-dynamic-proxy-protocol`, mc-router rewrites a forwarded header the same way if its source address is in a listed prefix. A connection without a PROXY header still reaches the backend without one, so use `-use-proxy-protocol` for clients that connect directly through the translator.

## Docker Multi-Architecture Image

The [multi-architecture image published at Docker Hub](https://hub.docker.com/repository/docker/itzg/mc-router) supports amd64, arm64, and arm32v6 (i.e. RaspberryPi).

## Timezone

The image bundles `tzdata` so log timestamps can match your local timezone. Pick one:

- Set the `TZ` environment variable, e.g. `TZ=America/New_York`
- Bind mount the host's zone file: `-v /etc/localtime:/etc/localtime:ro`

If neither is set, timestamps are in UTC.

## Log File

`-log-file` (env `LOG_FILE`) appends the logs to a file as well as writing them to stdout, for tools such as fail2ban that read a file. It's off by default.

mc-router opens the file once at startup and doesn't rotate or reopen it, so a rotated file keeps receiving logs under its old name. With logrotate, use `copytruncate`:

```
/var/log/mc-router.log {
    daily
    rotate 7
    copytruncate
}
```

Startup fails if the file can't be opened. Terminal colors are off while the option is set.

## Docker Compose Usage

The diagram below shows how this `docker-compose.yml` configures two Minecraft server services named `vanilla` and `forge`, which also become the internal network aliases. _Notice those services don't need their ports exposed since the internal networking allows for the inter-container access._

```yaml
services:
  vanilla:
    image: itzg/minecraft-server
    environment:
      EULA: "TRUE"
  forge:
    image: itzg/minecraft-server
    environment:
      EULA: "TRUE"
      TYPE: FORGE
  router:
    image: ${MC_ROUTER_IMAGE:-itzg/mc-router}
    depends_on:
      - forge
      - vanilla
    environment:
      MAPPING: |
        vanilla.example.com=vanilla:25565
        forge.example.com=forge:25565
    ports:
      - "25565:25565"
```

The `router` service is only one of the services that needs to exposed on the external network. The `MAPPING` declares how the hostname users will enter into their Minecraft client will map to the internal services.

![](docs/compose-diagram.png)

To test out this example, add these two entries to my "hosts" file:

```
127.0.0.1 vanilla.example.com
127.0.0.1 forge.example.com
```

### Using Docker auto-discovery

When running `mc-router` in a Docker environment you can pass the `--in-docker` or `--in-docker-swarm` command-line argument or set the environment variables `IN_DOCKER` or `IN_DOCKER_SWARM` to "true". With that, it will subscribe to the Docker event stream to react to container/service lifecycle changes (start, stop, pause, unpause, rename, network connect/disconnect for containers; create, update, remove for swarm services) and update routes immediately. An initial listing is performed on startup, and the stream is reconnected with exponential backoff on errors (e.g. daemon restart). To enable discovery, you have to set the `mc-router.host` label on the container. 

When using in Docker, make sure to volume mount the Docker socket into the container, such as

```yaml
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock:ro
```

#### User access to docker socket

> [!IMPORTANT]
> If getting "Permission denied" errors for the Docker socket, `/var/run/docker.sock`, then it is because **the image now runs the container as a non-root user by default**. The Docker socket is not readable or writable a regular user/group.
> Refer to one of the following notes for solutions.

> [!NOTE]
> One solution is to add the group ID of the docker system user to match your system. 
> Group ID 999 is the default for Docker's native installation on Linux. When using Docker Desktop it tends to assign the **root** group through as the socket owner.
>
> Find the group ID by using `stat -c '%g' /var/run/docker.sock` on your host.
>
> Typically on Linux, add the following to the container/service definition:
> ```yaml
> group_add:
>   # docker system user's group ID
>   - "999"
> ```
> 
> or with Docker Desktop
> ```yaml
> group_add:
>   # root user's group ID
>   - "0"
> ```
> 
> You can also simply "revert" to the previous behavior add add the following to the container/service definition:
> ```yaml
> user: root
> ```
> to the container/service definition.
 

> [!NOTE]
> If you would like to instead isolate the elevated access to the Docker socket, a socket proxy can be used such as [this example compose file for Docker Swarm](examples/swarm/compose.yml) and [this example Docker Compose file](examples/docker-autoscale-socket-proxy/compose.yml).

### Docker discovery labels

These are the labels on the containers are scanned for discovery and auto-scaling:

- `mc-router.host`: Used to configure the hostname the Minecraft clients would use to connect to the server. The container/service endpoint will be used as the routed backend. You can use more than one hostname by splitting it with a comma or newline. Whitespace around commas is automatically trimmed. For example: `"host1.com,host2.com"`, `"host1.com, host2.com"`, or `"host1.com\nhost2.com"`.
- `mc-router.port`: This value must be set to the port the Minecraft server is listening on. The default value is 25565.
- `mc-router.default`: Set this to a truthy value to make this server the default backend. Please note that `mc-router.host` is still required to be set.
- `mc-router.proxyProtocol`: Override outbound PROXY protocol for this container or Swarm service with `"true"` or `"false"`, including its default route. If omitted, inherit the global behavior. See [Per-route overrides](#per-route-overrides).
- `mc-router.network`: Specify the network you are using for the router if multiple are present in the container/service. You can either use the network ID, it's full name or an alias. For Docker containers, `-docker-network` sets a default for all containers without this label.
- `mc-router.auto-scale-up`: Per-container/service override to enable/disable auto scale up for Docker/Swarm. When true (or left unspecified and the global `-auto-scale-up` flag is enabled), mc-router will start the container or scale up the Swarm service when a client connects.
- `mc-router.auto-scale-down`: Per-container/service override to enable/disable auto scale down for Docker/Swarm. When true (or left unspecified and the global `-auto-scale-down` flag is enabled), mc-router will stop the container or scale down the Swarm service to 0 after it has been idle.
- `mc-router.auto-scale-asleep-motd`: Per-container/service override for MOTD to show when scaled to zero. If empty or not set the host will appear unresponsive.
- `mc-router.auto-scale-down-after`: Override the idle delay for this container or replicated Swarm service, for example `"1h"` for a vanilla server or `"12h"` for a modded server. Omit the label to inherit `-auto-scale-down-after`. Values must be positive Go durations such as `30s`, `10m`, or `12h`; invalid, empty, zero, or negative values log a warning and inherit the global delay. This setting does not enable auto scale down; use the existing global and per-resource enablement options.
- `mc-router.auto-scale-loading-motd`: Per-container/service override for MOTD to show while waking up. Supports replacing the `{duration}` token with the remaining Swarm restart delay if the task is waiting to retry. If empty or not set, the global `-auto-scale-loading-motd` value is used.
- `mc-router.auto-scale-wait-timeout`: Configure the maximum duration the router waits for the container or Swarm task to become reachable after scaling up (e.g. `"5m"` or `"300s"`). Defaults to 60s. Note: Since the Minecraft Java client has a strict connection timeout of 30 seconds, configuring this value above 30s is not recommended for player join connections.
- `mc-router.auto-scale-restart-delay-motd`: MOTD to show while the service is in a temporary restart delay (e.g. `"Server failed to start. Retrying in {duration}."`). Supports the `{duration}` countdown token, which dynamically updates.
- `mc-router.auto-scale-failed-motd`: MOTD to show if the container/service fails to start permanently or Swarm exhausts its restart policy (e.g. `"Server crashed and stopped retrying."`). Does not support the countdown token.

#### Docker Auto Scale Up/Down

To use scale-to-zero with Docker containers:

- Start mc-router with Docker discovery and scaling enabled, for example:

  ```bash
  docker run --rm \
    -p 25565:25565 \
    -v /var/run/docker.sock:/var/run/docker.sock:ro \
    itzg/mc-router \
    -in-docker -auto-scale-up -auto-scale-down -auto-scale-down-after=10m
  ```

- Label each Minecraft container with at least `mc-router.host`. You can also set per-container autoscale overrides using `mc-router.auto-scale-up` and `mc-router.auto-scale-down` labels.

For usage with docker compose refer to the [examples/docker-autoscale/compose.yml](examples/docker-autoscale/compose.yml) or [examples/docker-autoscale/compose-minimal.yml](examples/docker-autoscale/compose-minimal.yml) examples.

Behavior:

- When a client connects to a labeled hostname and the container is stopped or paused, mc-router will start/unpause it and wait until it becomes reachable (up to ~60s).
- While that wake-up is in progress and status pings are received, mc-router can return a loading MOTD (per-container override or `-auto-scale-loading-motd`).
- When no clients remain connected and the idle timer elapses (`-auto-scale-down-after`), mc-router gracefully stops the container.
- With `-auto-scale-wake-kick-message` set, a login to a stopped or still waking container is answered right away with a disconnect screen showing that message, while the container keeps starting in the background. Without it, the login is held until the container is reachable, which can exceed the Java client's ~30 second timeout. A server woken this way is scheduled to scale down like any other, even if the player never comes back.
- With `-auto-scale-wake-hold` set as well, such as `3m`, the login of a 1.13 or newer client is held instead and joins the server as soon as it is reachable, without having to join again. A login plugin request on the channel `mc-router:wait` every 10 seconds keeps the client, which shows "Negotiating...", from timing out. Older clients are still disconnected with the wake kick message, and so is a held client when the server is not reachable within the given duration. The wake itself gives up after its own timeout of 60 seconds by default, which ends the hold with the wake kick message, so raise that timeout (for Kubernetes the `mc-router.itzg.me/autoScaleWaitTimeout` annotation, for the scaler webhook `-auto-scale-webhook-wake-timeout`) along with the hold.

> [!NOTE]
> Native Swarm service scaling via `-auto-scale-up`/`-auto-scale-down` is supported in both VIP (Virtual IP) and DNSRR (DNS Round-Robin) modes. Bypassing the VIP (by routing directly to the task container IP) is automatically enabled when `replicas == 1` to prevent VIP routing delay. Note that DNSRR mode has not been actively tested.

#### Example Docker deployment

Refer to [this example compose file](docs/sd-docker.docker-compose.yml) to see how to
configure two different Minecraft servers and a `mc-router` instance for use with Docker service discovery.

The idle delay belongs to the scaling target, such as a Docker container, a replicated Swarm service, or a Kubernetes StatefulSet. All hostnames for the same target share one timer. The delay is configured on the scalable resource, so aliases do not supply competing timeout values. An omitted override inherits the global delay. Changing a delay does not move a pending timer's deadline; the new delay applies the next time a timer is started. Player connections continue to cancel the timer, and status requests only reset it when `-auto-scale-status-resets-down-timer` is enabled.

#### Example Docker Swarm deployment

Refer to [this example compose file](examples/swarm/compose.yml) to see how to
configure two different Minecraft servers and a `mc-router` instance for use with Docker Swarm service discovery.

Refer to the [section above](#user-access-to-docker-socket) for information on how to configure the Docker socket access.

### Webhook Auto Scale

For statically-configured routes (those defined via `-mapping`, `-default`, or the [routes config file](#routing-configuration)
rather than discovered from Docker/Kubernetes), auto scaling can be driven by a webhook instead of mc-router managing the
backend directly. This is useful when a **separate process** owns the scaling — for example a control-plane container that
starts/stops the backend via its own API.

Compared to running a local command, the webhook approach keeps the scaling privilege outside the router process: mc-router
needs no Docker socket, no Kubernetes credentials, and no shell, so it can run as a minimal/distroless, least-privilege
container. The scaling authority lives in a separately-secured receiver.

Configure a single scaler endpoint; the request body's `action` field distinguishes scale-up from scale-down:

```shell
mc-router \
  -default backend:25565 \
  -auto-scale-webhook-url http://scaler:8080/scale \
  -auto-scale-down-after 10m \
  -auto-scale-webhook-headers "Authorization=Bearer <token>"
```

- On the first connection to a route, mc-router POSTs an `{"action":"up"}` payload, then waits (up to
  `-auto-scale-webhook-wake-timeout`, default 60s) for the backend to become reachable before proxying.
- When no clients remain connected and the idle timer elapses (`-auto-scale-down-after`), mc-router POSTs an
  `{"action":"down"}` payload.
- Providing the URL is the opt-in; the separate `-auto-scale-up`/`-auto-scale-down` flags are not required for webhook scaling.

The request body is JSON. `serverAddress` is the route the client requested (empty for the default route); `backend` is the
configured `host:port`. Both come from mc-router's own configuration — a client can only select an existing route, never
influence the outbound request:

```json
{
  "action": "up",
  "serverAddress": "survival.example.com",
  "backend": "10.0.0.5:25565"
}
```

A non-2xx response (or a transport error) is treated as a failure: a failed scale-up aborts the connection, and a failed
scale-down is retried the next time the idle timer elapses. The asleep/loading MOTDs (`-auto-scale-asleep-motd`,
`-auto-scale-loading-motd`) work the same as for Docker/Kubernetes.

The scale-up response may **optionally** return the backend's current address as JSON, which overrides the configured
`backend` for that wake:

```json
{ "backend": "10.0.0.5:25565" }
```

This is useful when the backend's address is dynamic — for example a container whose IP changes on every start. The
receiver (which just started it) knows the live address and reports it, so mc-router connects there directly instead of
re-resolving the configured name against a possibly-stale DNS cache. The body is optional and lenient: an empty body, a
non-JSON body, or JSON without a `backend` field all leave the configured `backend` in effect. The scale-down response
body is ignored.

For a runnable local example — a small webhook receiver that starts/stops an `itzg/minecraft-server` container via Apple's
`container` CLI — see [docs/webhook-scaler](docs/webhook-scaler/README.md).

## Routing Configuration

The routing configuration allows routing via a config file rather than a command. 
You need to set `-routes-config` or `ROUTES_CONFIG` env variable.
The following shows a JSON file for routes config, where `default-server` can also be `null` or omitted:

```json
{
  "default-server": "vanilla:25565",
  "mappings": {
    "vanilla.example.com": "vanilla:25565",
    "forge.example.com": {"backend": "forge:25565", "proxy-protocol": false}
  }
}
```

Both `mappings` entries and `default-server` accept a backend string or an object with per-route settings. Objects require a nonempty `backend` and reject unknown fields. Use the file spelling `proxy-protocol`, rather than the API spelling `proxyProtocol`. A string or an omitted/null override inherits the global PROXY behavior. See [Per-route overrides](#per-route-overrides) for examples and dynamic-mode behavior.

Sending a SIGHUP signal will cause mc-router to reload the routes config and any configured allow/deny config files from disk. This file can also be watched for changes by setting `-routes-config-watch` or the env variable `ROUTES_CONFIG_WATCH` to "true".

When a global [webhook auto scaler](#webhook-auto-scale) is configured, it is attached to every route loaded from this file; the requested server address is sent in each scale request so the receiver can tell the routes apart.

## Client IP Allow/Deny List

Client connections can be allowed or denied by IP address or CIDR using `-clients-to-allow` and `-clients-to-deny`, or from a config file passed with `-clients-allow-deny` (`CLIENTS_ALLOW_DENY`). Entries from the file are combined with entries from the flags. Allow entries take precedence over deny entries, so if any allow entry is configured from either source, only matching clients are allowed.

The file can be JSON using the same `allowlist` and `denylist` property names as the player allow/deny list (`allow` and `deny` are accepted as aliases):

```json
{
  "allowlist": ["10.0.0.0/8"],
  "denylist": ["203.0.113.5", "2001:db8::/32"]
}
```

Alternatively, the file can be a newline-delimited list of addresses or CIDRs to deny. Blank lines and lines starting with `#` are ignored, making it convenient to update from tools such as fail2ban:

```text
# fail2ban
203.0.113.5
198.51.100.0/24
```

Set `-clients-allow-deny-watch` (`CLIENTS_ALLOW_DENY_WATCH`) to watch the file and apply changes without a restart, including when the file is replaced or updated through a Kubernetes ConfigMap. The file may be absent at startup and will be loaded once created. Send SIGHUP to reload the file manually, or restart the router. Reloads are debounced, and invalid entries leave the previous rules in place. For the JSON format, see the [json schema](docs/client-allow-deny-list.schema.json).

## Auto Scale Allow/Deny List

The allow/deny list configuration allows limiting which players can scale up servers when using the `-auto-scale-up` option (`AUTO_SCALE_UP` env variable) and which players can cancel an active down scaler when using the `-auto-scale-down` option (`AUTO_SCALE_DOWN` env variable). Global allow/deny lists can be configured that apply to all backend servers, but server-specific lists can be added as well. There are a few important things to note about the configuration:
- Set `-auto-scale-allow-deny-watch` (`AUTO_SCALE_ALLOW_DENY_WATCH`) to watch the config file and apply changes without a restart, including when the file is replaced or updated through a Kubernetes ConfigMap. Send SIGHUP to reload it manually. Invalid updates leave the previous rules in place, and a non-watched config file requires a restart or SIGHUP to pick up changes.
- Allowlists always take priority over denylists. This means if a player is included in a sever-specific allowlist and the global denylist, the player will still be considered allowed on that server. If a player is listed in both a global allowlist and denylist, the denylist entry will be ignored.
- Player entries only require a `uuid` or `name`. Both will be checked if specified, but otherwise a `uuid` will take priority over a `name`.

An example configuration might look something like:

```json
{
  "global": {
    "denylist": [
      {"uuid": "<some player's uuid>", "name": "<some player's name>"}
    ]
  },
  "servers": {
    "my.server.domain": {
      "allowlist": [
        {"uuid": "<some player's uuid>"}
      ]
    },
    "my.other-server.domain": {
      "denylist": [
        {"uuid": "<some player's uuid>"}
      ]
    }
  }
}
```

In the example, players in the `my.server.domain` allowlist will be able to scale up `my.server.domain`. Players in the global denylist and the `my.other-server.domain` denylist will **not** be able to scale up `my.other-server.domain`. Any servers not listed in the config will also be affected by the global allowlist. Note that if a global allowlist is specified, no denylists will have any effect as that global allowlist will affect all servers.

For more information on the allow/deny list configuration, see the [json schema](docs/allow-deny-list.schema.json).

## Kubernetes Usage

### Using Kubernetes Service auto-discovery

When running `mc-router` as a Kubernetes Pod and you pass the `--in-kube-cluster` command-line argument, then it will automatically watch for any services annotated with
- `mc-router.itzg.me/externalServerName` : The value of the annotation will be registered as the external hostname Minecraft clients would used to connect to the routed service. The service is used as the routed backend. You can use more hostnames by splitting them with comma or newline. Whitespace around commas is automatically trimmed. For example: `"host1.com,host2.com"`, `"host1.com, host2.com"`, or multi-line values.
- `mc-router.itzg.me/defaultServer` : When set to "true", the service is used as the default if no other `externalServiceName` annotations applies.
- `mc-router.itzg.me/proxyProtocol` : Override outbound PROXY protocol for this Service with `"true"` or `"false"`, including when it supplies the default route. If omitted, inherit the global behavior. See [Per-route overrides](#per-route-overrides).
- `mc-router.itzg.me/proxyServerName` : When using a proxy server like Velocity or BungeeCord, this annotation specifies the proxy's address to route traffic to. The Service endpoint is still used for auto-scaling operations, allowing mc-router to scale the backend StatefulSet while routing client connections to the proxy. See [Using with Velocity/BungeeCord proxies](#using-with-velocitybungeecord-proxies) for details.

By default, the router will watch all namespaces for those services; however, a specific namespace can be specified using the `KUBE_NAMESPACE` environment variable. The pod's own namespace could be set using:

```yaml
     - name: KUBE_NAMESPACE
       valueFrom:
         fieldRef:
           fieldPath: metadata.namespace
```

For example, start `mc-router`'s container spec with

```yaml
image: itzg/mc-router
name: mc-router
args: ["--in-kube-cluster"]
```

and configure the backend minecraft server's service with the annotation:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: mc-forge
  annotations:
    "mc-router.itzg.me/externalServerName": "external.host.name"
```

you can use multiple host names:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: mc-forge
  annotations:
    "mc-router.itzg.me/externalServerName": "external.host.name,other.host.name"
```
or with newlines and optional whitespace:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: mc-forge
  annotations:
    "mc-router.itzg.me/externalServerName": |
      external.host.name
      other.host.name
```

The `Role` or `ClusterRole` bound to the service account should have the rules:

```yaml
rules:
  - apiGroups: [""]
    resources: ["services"]
    verbs: ["watch","list"]
```

and if using StatefulSet auto-scaling additionally

```yaml
  - apiGroups: ["apps"]
    resources: ["statefulsets"]
    verbs: ["watch","list","patch"]
  - apiGroups: ["apps"]
    resources: ["statefulsets/scale"]
    verbs: ["get"]
```

> [!NOTE]
> The `patch` verb is preferred for scaling operations as it provides atomic updates and prevents concurrency conflicts. For backward compatibility, mc-router will automatically fall back to using `get` + `update` if `patch` is not permitted, but this may result in occasional scaling conflicts in high-traffic scenarios.

### Service parsing

To detrmine the endpoint mc-router will pick the host from `spec.clusterIP` by default, if the service is of type `ExtenalName` it will use `spec.externalName` instead.

For the port it will look in `spec.ports` for a port named `mc-router`, if not present `minecraft` or, if neither port names exist, it will use default minecraft port value 25565.

### Example Kubernetes deployment

[This example deployment](docs/k8s-example-auto.yaml)
* Declares an `mc-router` service that exposes a node port 25565
* Declares a service account with access to watch and list services
* Declares `--in-kube-cluster` in the `mc-router` container arguments
* Two "backend" Minecraft servers are declared each with an
  `"mc-router.itzg.me/externalServerName"` annotation that declares their external server name(s)

```bash
kubectl apply -f https://raw.githubusercontent.com/itzg/mc-router/main/docs/k8s-example-auto.yaml
```

![](docs/example-deployment-auto.drawio.png)

##### Notes
* This deployment assumes two persistent volume claims: `mc-stable` and `mc-snapshot`
* I extended the allowed node port range by adding `--service-node-port-range=25000-32767`
  to `/etc/kubernetes/manifests/kube-apiserver.yaml`

##### Auto Scale Up/Down

The `-auto-scale-up` flag argument makes the router "wake up" any stopped backend servers by changing `replicas: 0` to `replicas: 1`. The `-auto-scale-down` flag argument makes the router shut down any running backend servers with no active connections by changing `replicas: 1` to `replicas: 0`. The scale down will occur after a configurable (using the `-auto-scale-down-after` argument) waiting period, such as `10m` (10 minutes), `2h` (2 hours), etc. If any players connect to the server during this period the scale down will be canceled. It is recommended to set this value high enough so a temporary player disconnect will not immediately shut down the server (`1m` or higher).

Both options require using `kind: StatefulSet` instead of `kind: Service` for the Minecraft backend servers.

They also require the `ClusterRole` to permit `patch` for `statefulsets`,
e.g. like this (or some equivalent more fine-grained one to only watch/list services+statefulsets, and patch statefulsets):

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: services-watcher
rules:
- apiGroups: [""]
  resources: ["services"]
  verbs: ["watch","list"]
- apiGroups: ["apps"]
  resources: ["statefulsets"]
  verbs: ["watch","list","patch"]
- apiGroups: ["apps"]
  resources: ["statefulsets/scale"]
  verbs: ["get"]
```

> [!NOTE]
> The `patch` verb is preferred for scaling operations as it provides atomic updates and prevents concurrency conflicts. For backward compatibility, mc-router will automatically fall back to using `get` + `update` if `patch` is not permitted, but this may result in occasional scaling conflicts in high-traffic scenarios.

Make sure to set `StatefulSet.metadata.name` and `StatefulSet.spec.serviceName` to the same value;
otherwise, autoscaling will not trigger:

```yaml
apiVersion: v1
kind: Service
metadata:
  name: mc-forge
  annotations:
    "mc-router.itzg.me/defaultServer": "true"
    "mc-router.itzg.me/externalServerName": "external.host.name"
spec:
  type: ClusterIP
---
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: mc-forge
spec:
  serviceName: mc-forge
  selector:
    matchLabels:
      app: mc-forge
  template:
    metadata:
      labels:
        app: mc-forge
    spec:
      containers:
        - name: mc
```

You can also opt-out of auto-scaling per server by setting the following annotations on the `Service` object:
- `mc-router.itzg.me/autoScaleUp=false`
- `mc-router.itzg.me/autoScaleDown=false`

Set `mc-router.itzg.me/autoScaleDownAfter` on the **StatefulSet metadata** (not its pod template or Service) to override its idle delay:

```yaml
metadata:
  annotations:
    mc-router.itzg.me/autoScaleDownAfter: "12h"
```

Omitting this annotation inherits `-auto-scale-down-after`. Values must be positive Go durations; invalid, empty, zero, or negative values log a warning and inherit the global delay. This annotation changes the delay only: it does not enable autoscaling when the global scaling machinery is disabled. All hostnames for the same Service reference its StatefulSet policy, including its default route. The Service annotation is ignored. Initial idle scheduling waits until the StatefulSet metadata has been discovered. Existing timer deadlines are preserved when the annotation changes.

Example server with auto-scaling disabled explicitly:
```yaml
apiVersion: v1
kind: Service
metadata:
  name: mc-forge
  annotations:
    "mc-router.itzg.me/externalServerName": "external.host.name"
    "mc-router.itzg.me/autoScaleUp": "false"
    "mc-router.itzg.me/autoScaleDown": "false"
```

To override the MOTD shown when the server is scaled down or scaling up, you can use the following annotations on the `Service object`:
- `mc-router.itzg.me/autoScaleAsleepMOTD`
- `mc-router.itzg.me/autoScaleLoadingMOTD`

You can also customize how long the router will wait for a scaling backend to become reachable (default: 60s):
- `mc-router.itzg.me/autoScaleWaitTimeout` (e.g. `2m`, `30s`). Note: Since the Minecraft Java client has a strict connection timeout of 30 seconds, configuring this value above 30s is not recommended for player join connections.

Example server with custom MOTD and timeout:
```yaml
apiVersion: v1
kind: Service
metadata:
  name: mc-forge
  annotations:
    "mc-router.itzg.me/externalServerName": "external.host.name"
    "mc-router.itzg.me/autoScaleAsleepMOTD": "Server is sleeping"
    "mc-router.itzg.me/autoScaleLoadingMOTD": "Server is loading"
    "mc-router.itzg.me/autoScaleWaitTimeout": "90s"
```

#### Using with Velocity/BungeeCord proxies

When using a proxy server like Velocity or BungeeCord, you can use the `mc-router.itzg.me/proxyServerName` annotation to route client connections to the proxy while still allowing mc-router to auto-scale the backend StatefulSet. This is useful when you want to:

1. Route all client traffic through a proxy server (for cross-server features, permissions, etc.)
2. Maintain auto-scaling capabilities for individual backend servers
3. Separate routing (to proxy) from scaling (backend StatefulSet)

Example configuration:

```yaml
# Velocity/BungeeCord proxy service (always running)
apiVersion: v1
kind: Service
metadata:
  name: velocity-proxy
spec:
  selector:
    app: velocity
  ports:
    - name: minecraft
      port: 25577
---
# Backend Minecraft server with auto-scaling
apiVersion: v1
kind: Service
metadata:
  name: mc-survival
  annotations:
    # External hostname that clients connect to
    "mc-router.itzg.me/externalServerName": "survival.example.com"
    # Route traffic to the proxy instead of directly to this service
    "mc-router.itzg.me/proxyServerName": "velocity-proxy:25577"
spec:
  selector:
    app: mc-survival
  ports:
    - name: minecraft
      port: 25565
---
# Backend StatefulSet that can be scaled to zero
apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: mc-survival
spec:
  serviceName: mc-survival
  replicas: 0  # Can be scaled from 0 to 1 automatically
  selector:
    matchLabels:
      app: mc-survival
  template:
    metadata:
      labels:
        app: mc-survival
    spec:
      containers:
        - name: mc
          image: itzg/minecraft-server
          # ... container configuration
```

In this configuration:
- Clients connecting to `survival.example.com` are routed to `velocity-proxy:25577`
- When a client connects, mc-router scales the `mc-survival` StatefulSet from 0 to 1 replicas
- The proxy handles the actual game connections to the backend server
- When idle, mc-router scales the StatefulSet back to 0 replicas

> [!NOTE]
> The proxy server must be configured to connect to the backend server at `mc-survival:25565` (the Service endpoint) and handle the case where the backend may not be available immediately during scale-up.

### Troubleshooting

First and foremost, enable debug logs on mc-router by setting the `DEBUG` environment variable to "true". With that, the logs will be fairly verbose with information about incoming connections, handshake processing, backend service discovery, and backend connection establishment and teardown.

If backend service discovery doesn't seem to be happening, then double-check the service annotations, [described above](#using-kubernetes-service-auto-discovery), are applied to the backend `Service` objects and that those are selecting a Minecraft service deployment each.

If the client reports "Connection refused" check:

- `Service` type is configured as `NodePort` (or `LoadBalancer` if applicable)
- Use `kubectl describe service mc-router` for the next few steps
  - If running on a home network, ensure the public internet router is port forwarding TCP 25565 to one of the kubernetes nodes and the reported `NodePort` value, usually in the 30000-32767 range.
  - Ensure the `Endpoints` field contains at least one entry referencing the cluster IP address of the mc-router `Pod`. If not, check that the `Selector` matches the labels on the mc-router `Pod`.

## REST API

### Configuration
* `-api-binding` needs to be set for the API to start
* `-api-key` can optionally be set to add authentication, each request will need to have the `X-API-KEY` header set to work
* `-api-allowed-origins` can optionally be set to configure CORS, useful if you want to use scripts to access the API

### Endpoints
* `GET /routes` (with `Accept: application/json`)

  Retrieves the currently configured routes
  ```json5
  {
    "serverAddress": {
      "backend": "HOST:PORT", // The address the client is routed to
      "proxyProtocol": false, // Included only when an override is explicitly configured
      "scalingTarget": "HOST:PORT" // The address of the actual minecraft server (will differ from backend when a proxy is configured)
    }
  }
  ```

* `POST /routes` (with `Content-Type: application/json`)

  Registers a route given a JSON body structured like:
  ```json
  {
    "serverAddress": "CLIENT REQUESTED SERVER ADDRESS",
    "backend": "HOST:PORT",
    "proxyProtocol": false
  }
  ```

* `POST /defaultRoute` (with `Content-Type: application/json`)

  Registers a default route to the given backend. JSON body is structured as:
  ```json
  {
    "backend": "HOST:PORT",
    "proxyProtocol": false
  }
  ```

For both POST endpoints, `proxyProtocol` is optional: `true` generates a PROXY v2 header, `false` suppresses outbound headers, and omitted or `null` clears the override to inherit global behavior. When a routes config file is enabled, API changes persist the override using the file's `proxy-protocol` spelling. See [Per-route overrides](#per-route-overrides).

* `DELETE /routes/{serverAddress}`

  Deletes an existing route for the given `serverAddress`

## ngrok

mc-router has built-in support to run as an [ngrok agent](https://ngrok.com/docs/secure-tunnels/ngrok-agent/). To enable this support, pass [an ngrok authtoken](https://ngrok.com/docs/secure-tunnels/ngrok-agent/tunnel-authtokens/#per-agent-authtokens) to the command-line argument or environment variable, [shown above](#usage).

### Ngrok Quick Start

Create/access an ngrok account and [allocate an agent authtoken from the dashboard](https://dashboard.ngrok.com/tunnels/authtokens).

In a new directory, create a file called `.env` with the allocated token

```dotenv
NGROK_TOKEN=...
```

In the same directory, create the following compose file:

```yaml
version: "3.8"

services:
  mc:
    image: itzg/minecraft-server
    environment:
      EULA: true
    volumes:
      - mc-data:/data
    # No port mapping since mc-router connects over compose network
  router:
    image: itzg/mc-router
    environment:
      DEFAULT: mc:25565
      NGROK_TOKEN: ${NGROK_TOKEN}
    # No port mapping needed since it routes through ngrok tunnel

volumes:
  mc-data: {}
```

Start the compose project:

```shell
docker compose up -d
```

Grab the mc-router logs using:

```shell
docker compose logs router
```

From those logs, locate the `ngrokUrl` parameter from the "Listening" info log message, such as `tcp://8.tcp.ngrok.io:99999`.

In the Minecraft client, the server address will be the part after the "tcp://" prefix, such as `8.tcp.ngrok.io:99999`.

## Metrics

Metrics are enabled by setting `-metrics-backend`. With `prometheus`, they are served at `/metrics` of the API, which requires `-api-binding`.

In Prometheus, metrics that are reported per server are labeled with the address of the configured route, in `host` for `mc_router_backend_connections` and in `server_address` for the others. All connections that use the default route are labeled `default`, whatever address the client requested. The `route_type` label is `configured` or `default`, which tells the default route from a configured route that is named `default`.

The expvar backend does not support metric labels, so its active connection and active player metrics are aggregates across all routes.

With `-record-logins`, these are also reported:

| Metric                           | Description                                  |
|----------------------------------|----------------------------------------------|
| `mc_router_server_active_player` | The number of active players per server       |
| `mc_router_server_logins`        | The total number of player logins per server |

> [!NOTE]
> Metrics do not identify players, since each player would add a time series that is kept until restart. To track the activity of individual players, use the `connect` and `disconnect` events of the [webhook](#webhook-support), which include the player and the requested server address.

## Webhook Support

Refer to [the usage section above](#usage) for `-webhook-*` argument descriptions.

### Sample connect event payloads

The following are sample payloads for the `connect` webhook events.

#### Successful player backend connection

```json
{
  "event": "connect",
  "timestamp": "2025-04-20T22:26:30.2568775-05:00",
  "status": "success",
  "client": {
    "host": "127.0.0.1",
    "port": 56860
  },
  "server": "localhost",
  "player": {
    "name": "itzg",
    "uuid": "5cddfd26-fc86-4981-b52e-c42bb10bfdef"
  },
  "backend": "localhost:25566"
}
```

> [!NOTE]
> `client` refers to the machine where the Minecraft client is connecting from and is conveyed separately from the `player` starting a session. As seen below, the player information may not always be present, such as when the client is pinging the server list.

#### Successful server ping backend connection

> [!NOTE]
> The `player` is absent in this payload since the Minecraft client does not send player information in the server ping request.

```json
{
  "event": "connect",
  "timestamp": "2025-04-20T22:26:30.2568775-05:00",
  "status": "success",
  "client": {
    "host": "127.0.0.1",
    "port": 56396
  },
  "server": "localhost",
  "backend": "localhost:25566"
}
```

#### Missing backend

In this the status is `"missing-backend"` since the requested server `invalid.example.com` does not have a configured/discovered backend entry.

```json
{
  "event": "connect",
  "timestamp": "2025-04-20T22:26:30.2568775-05:00",
  "status": "missing-backend",
  "client": {
    "host": "127.0.0.1",
    "port": 56891
  },
  "server": "invalid.example.com",
  "player": {
    "name": "itzg",
    "uuid": "5cddfd26-fc86-4981-b52e-c42bb10bfdef"
  },
  "error": "No backend found"
}
```

#### Failed backend connection

In this case the `status` is `"failed-backend-connection"` indicating that a backend server was located but a connection could not be established from mc-router.

```json
{
  "event": "connect",
  "timestamp": "2025-04-20T22:26:30.2568775-05:00",
  "status": "failed-backend-connection",
  "client": {
    "host": "127.0.0.1",
    "port": 56905
  },
  "server": "localhost",
  "player": {
    "name": "itzg",
    "uuid": "5cddfd26-fc86-4981-b52e-c42bb10bfdef"
  },
  "backend": "localhost:25566",
  "error": "dial tcp [::1]:25566: connectex: No connection could be made because the target machine actively refused it."
}
```

#### Route added

> [!IMPORTANT] 
> This event type is disabled by default. Enable with `-webhook-events route-added`

```json
{
  "event": "route-added",
  "timestamp": "2025-04-20T22:26:30.2568775-05:00",
  "server": "localhost",
  "backend": "localhost:25566"
}
```

#### Route removed

> [!IMPORTANT]
> This event type is disabled by default. Enable with `-webhook-events route-removed`

```json
{
  "event": "route-removed",
  "timestamp": "2025-04-20T22:26:30.2568775-05:00",
  "server": "localhost"
}
```

#### Default route set

> [!IMPORTANT]
> This event type is disabled by default. Enable with `-webhook-events default-route-set`

```json
{
  "event": "default-route-set",
  "timestamp": "2025-04-20T22:26:30.2568775-05:00",
  "backend": "localhost:25566"
}
```

#### Default route removed

> [!IMPORTANT]
> This event type is disabled by default. Enable with `-webhook-events default-route-removed`

```json
{
  "event": "default-route-removed",
  "timestamp": "2025-04-20T22:26:30.2568775-05:00"
}
```

## Community Solutions

- **[MC Router Discovery](https://github.com/Seedloaf/mc-router-discovery):** A lightweight sidecar to ensure mc-router is in sync with your list of running servers.
- **[svc-router](https://github.com/JLSchuler99/svc-router):** A sidecar router that uses mc-router webhooks to route traffic for the Simple Voice Chat mod to the correct backend server.
- **[mcserver-host-manager](https://github.com/JonasB2497/mcserver-host-manager):** A simple sidecar for starting and stopping external servers while having mc-router running on power efficient hardware.

## Development

Refer to [DEVELOPMENT.md](DEVELOPMENT.md)

## Related Projects

* https://github.com/haveachin/infrared
