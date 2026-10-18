package config

import "time"

// Default returns the baseline Config used before any YAML, env, or flag
// overrides are applied.
func Default() Config {
	return Config{
		Listen:   "127.0.0.1:9090",
		LogLevel: "info",
		Storage: StorageConfig{
			Path: "/var/lib/owl/owl.db",
			Retention: RetentionPolicy{
				Time:     30 * 24 * time.Hour, // 30 days
				Size:     0,                   // disabled unless user opts in
				Interval: 30 * time.Minute,
			},
			HeadWindow:    2 * time.Hour,
			FlushInterval: 10 * time.Minute,
		},
		Scrape: ScrapeConfig{
			DefaultInterval: 30 * time.Second,
			DefaultTimeout:  10 * time.Second,
		},
		Docker: DockerConfig{
			Enabled:    false,
			SocketPath: "/var/run/docker.sock",
			Metrics: DockerMetricsConfig{
				Enabled:  false,
				Interval: 30 * time.Second,
			},
			Discovery: DockerDiscoveryConfig{
				Enabled:     false,
				LabelPrefix: "owl.scrape",
				Interval:    30 * time.Second,
			},
		},
		Host: HostConfig{
			Enabled:         false,
			ProcPath:        "/proc",
			SysPath:         "/sys",
			FilesystemsPath: "/host/fs",
			Interval:        30 * time.Second,
		},
		Dashboards: DashboardsConfig{
			Dir:           "/etc/owl/dashboards",
			Watch:         false,
			WatchInterval: 5 * time.Second,
		},
		Events: EventsConfig{
			Enabled: false,
		},
	}
}
