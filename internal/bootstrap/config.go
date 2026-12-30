package bootstrap

import (
	"errors"
	"net"
	"net/url"
	"strconv"
	"time"

	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/v2"
)

type config struct {
	address    string
	dependency string
	drain      time.Duration
}

func localAddress(address string) bool {
	host, port, err := net.SplitHostPort(address)
	n, parseErr := strconv.ParseUint(port, 10, 16)
	return err == nil && net.ParseIP(host).IsLoopback() && parseErr == nil && n > 0 && strconv.FormatUint(n, 10) == port
}

func loadConfig(command string, environ func() []string) (config, error) {
	k := koanf.New(".")
	if err := k.Load(env.Provider(".", env.Opt{Prefix: "MEDCATION_", EnvironFunc: environ}), nil); err != nil {
		return config{}, errors.New("cannot read runtime configuration")
	}
	prefix := "MEDCATION_API_"
	switch command {
	case "bff":
		switch k.String("MEDCATION_BFF_MODE") {
		case "ordinary":
			prefix = "MEDCATION_BFF_ORDINARY_"
		case "privileged":
			prefix = "MEDCATION_BFF_PRIVILEGED_"
		default:
			return config{}, errors.New("MEDCATION_BFF_MODE must be ordinary or privileged")
		}
	case "api":
	default:
		return config{}, errors.New("unknown runtime")
	}
	c := config{address: k.String(prefix + "LISTEN"), dependency: k.String(prefix + "DEPENDENCY_URL"), drain: 10 * time.Second}
	if !localAddress(c.address) {
		return config{}, errors.New(prefix + "LISTEN requires a loopback IP and port")
	}
	u, err := url.Parse(c.dependency)
	host, port, _ := net.SplitHostPort(c.address)
	if err != nil || u.Scheme != "http" || !localAddress(u.Host) || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return config{}, errors.New(prefix + "DEPENDENCY_URL requires a separate local HTTP endpoint")
	}
	if port == u.Port() && net.ParseIP(host).Equal(net.ParseIP(u.Hostname())) {
		return config{}, errors.New(prefix + "DEPENDENCY_URL must not point to this listener")
	}
	if k.Exists(prefix + "DRAIN") {
		c.drain, err = time.ParseDuration(k.String(prefix + "DRAIN"))
		if err != nil || c.drain <= 0 {
			return config{}, errors.New(prefix + "DRAIN requires a positive duration")
		}
	}
	return c, nil
}
