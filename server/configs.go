package server

import "time"

type WebhookConfig struct {
	Url         string            `usage:"If set, a POST request that contains connection status notifications will be sent to this HTTP address"`
	Headers     map[string]string `usage:"Zero or more 'key=value' headers added to webhook requests, e.g. for authentication tokens"`
	RequireUser bool              `default:"false" usage:"Indicates if the webhook will only be called if a user is connecting rather than just server list/ping"`
	Timeout     time.Duration     `default:"30s" usage:"Timeout for each connection status notification request"`
	Events      []WebhookEvent    `default:"connect,disconnect" usage:"Comma delimited list of events to send to the webhook. Valid values are connect, disconnect, route-added, route-removed, default-route-set, default-route-removed"`
}

type AutoScale struct {
	Up                    bool          `usage:"Scale from zero on access. For Kubernetes, increases StatefulSet replicas from 0 to 1. For Docker, starts or unpauses the container when accessed"`
	Down                  bool          `default:"false" usage:"Scale to zero after idle. For Kubernetes, decreases StatefulSet replicas from 1 to 0. For Docker, gracefully stops the container when there are no connections"`
	DownAfter             time.Duration `default:"10m" usage:"Server scale down delay after there are no connections"`
	StatusResetsDownTimer bool          `default:"false" usage:"Reset the scale down timer when status requests are proxied; by default only player login connections reset it"`
	AllowDeny             string        `usage:"Path to config for server allowlists and denylists. If a global/server entry is specified, only players allowed to connect to the server will be able to trigger a scale up when -auto-scale-up is enabled or cancel active down scalers when -auto-scale-down is enabled"`
	AllowDenyWatch        bool          `usage:"Watch for changes to the allow/deny config file"`
	AsleepMOTD            string        `usage:"MOTD to display when auto-scaled down servers are accessed; if empty, no status will be served"`
	LoadingMOTD           string        `usage:"MOTD to display while auto-scaled Docker servers are waking up; if empty, asleep status will be served"`
	WakeKickMessage       string        `usage:"If set, a player logging in to a scaled-down or still waking server is immediately disconnected with this message while the server keeps waking up, instead of holding the login until the server is ready (the Java client gives up after about 30 seconds)"`
	WakeHold              time.Duration `usage:"If set along with -auto-scale-wake-kick-message, the login of a 1.13 or newer client to a scaled-down or still waking server is held for up to this long and relayed once the server is ready, while login plugin requests keep the client from timing out. Older clients, and held ones when the time is up, are disconnected with the wake kick message"`
	Webhook               AutoScaleWebhookConfig
}

// AutoScaleWebhookConfig enables scaling of statically-configured routes by
// POSTing to an external HTTP receiver, which owns the start/stop of the
// backend. This keeps the scaling privilege out of the router process.
type AutoScaleWebhookConfig struct {
	Url         string            `usage:"If set, statically-configured backends are scaled up on access and down after idle by POSTing to this URL"`
	Headers     map[string]string `usage:"Zero or more 'key=value' headers added to scaler webhook requests, e.g. for authentication tokens"`
	Timeout     time.Duration     `default:"30s" usage:"Timeout for each scaler webhook request"`
	WakeTimeout time.Duration     `default:"60s" usage:"Maximum time to wait for the backend to become reachable after a scale-up webhook"`
}

type RoutesConfig struct {
	Config      string `usage:"Name or full [path] to routes config file"`
	ConfigWatch bool   `usage:"Watch for config file changes"`
}

type NgrokConfig struct {
	Token      string `usage:"If set, an ngrok tunnel will be established. It is HIGHLY recommended to pass as an environment variable."`
	RemoteAddr string `usage:"If set, the TCP address to request for this edge"`
}

type ApiConfig struct {
	Binding        string   `usage:"The [host:port] bound for servicing API requests"`
	Key            string   `usage:"A key used for authenticating with the API"`
	AllowedOrigins []string `usage:"Comma delimited list of origins allowed to use the API"`
}

type Config struct {
	Port                   int               `default:"25565" usage:"The [port] bound to listen for Minecraft client connections"`
	Default                string            `usage:"host:port of a default Minecraft server to use when mapping not found"`
	Mapping                map[string]string `usage:"Comma or newline delimited or repeated mappings of externalHostname=host:port"`
	Api                    ApiConfig         `usage:"Api configuration"`
	CpuProfile             string            `usage:"Enables CPU profiling and writes to given path"`
	ConnectionRateLimit    int               `default:"1" usage:"Max number of connections to allow per second"`
	BackendDialTimeout     time.Duration     `default:"2s" usage:"Timeout for establishing the TCP connection to a backend. Bounds how long a dial to a scaled-to-zero server's Service (no endpoints) waits before the auto-scale asleep MOTD / scale-up fallback is served; operators with fast on-cluster backends can lower it so that fallback fires sooner"`
	InKubeCluster          bool              `usage:"Use in-cluster Kubernetes config"`
	KubeConfig             string            `usage:"The path to a Kubernetes configuration file"`
	KubeNamespace          string            `usage:"The namespace to watch or blank for all, which is the default"`
	InDocker               bool              `usage:"Use Docker service discovery"`
	InDockerSwarm          bool              `usage:"Use Docker Swarm service discovery"`
	DockerSocket           string            `usage:"Path to Docker socket to use"`
	DockerTimeout          time.Duration     `usage:"Timeout (as duration) for the Docker integrations"`
	DockerRefreshInterval  time.Duration     `usage:"Deprecated and ignored: Docker discovery is now event-driven"`
	DockerApiVersion       string            `usage:"Instead of auto-negotiating, use specific Docker API version"`
	DockerNetwork          string            `usage:"Default network for Docker containers attached to more than one network, matched like the mc-router.network label, which takes precedence"`
	MetricsBackend         string            `default:"discard" usage:"Backend to use for metrics exposure/publishing: discard,expvar,influxdb,prometheus"`
	MetricsBackendConfig   MetricsBackendConfig
	MetricsRateLimitPeriod time.Duration `default:"1s" usage:"The period at which the rate limit bucket's metrics are set: 0 to disable (default 1s)"`
	UseProxyProtocol       bool          `default:"false" usage:"Send PROXY protocol to backend servers"`
	ReceiveProxyProtocol   bool          `default:"false" usage:"Receive PROXY protocol from backend servers, by default trusts every proxy header that it receives, combine with -trusted-proxies to specify a list of trusted proxies"`
	DynamicProxyProtocol   bool          `default:"false" usage:"Accept connections with or without PROXY protocol. When a connection supplies a PROXY header, it is forwarded to the backend. Cannot be combined with -receive-proxy-protocol or -use-proxy-protocol"`
	TrustedProxies         []string      `usage:"Comma delimited list of CIDR notation IP blocks to trust when receiving PROXY protocol"`
	NAT64Prefixes          []string      `flag:"nat64-prefixes" env:"NAT64_PREFIXES" usage:"Comma delimited list of NAT64 prefixes, such as 64:ff9b::/96. For a client address within a prefix, the embedded IPv4 address is used for client filtering, logging, webhooks, and PROXY protocol"`
	RecordLogins           bool          `default:"false" usage:"Log and generate metrics on player logins. Metrics only supported with influxdb or prometheus backend"`
	Routes                 RoutesConfig
	Ngrok                  NgrokConfig
	AutoScale              AutoScale

	ClientsToAllow        []string `usage:"Zero or more client IP addresses or CIDRs to allow. Takes precedence over deny."`
	ClientsToDeny         []string `usage:"Zero or more client IP addresses or CIDRs to deny. Ignored if any configured to allow"`
	ClientsAllowDeny      string   `usage:"Path to config for client IP allowlists and denylists, either JSON or a newline-delimited denied address list"`
	ClientsAllowDenyWatch bool     `usage:"Watch for changes to the client IP allow/deny config file"`

	SimplifySRV bool `default:"false" usage:"Simplify fully qualified SRV records for mapping"`

	Webhook WebhookConfig `usage:"Webhook configuration"`
}
