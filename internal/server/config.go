package server

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"strings"
)

// Config comes from environment variables (Docker-friendly).
type Config struct {
	Listen string // MON_LISTEN, default ":8080"
	DSN    string // MON_DB_DSN, e.g. monitoring:pw@tcp(mariadb:3306)/monitoring
	// DBTLS encrypts the MariaDB connection: true (verify the certificate),
	// skip-verify (encrypt only), preferred (TLS if offered) or false.
	// Empty leaves it to a tls= parameter in MON_DB_DSN.
	DBTLS string // MON_DB_TLS
	// DBCA is a PEM file of the CA that signed the DB certificate (implies
	// DBTLS=true), for a DB with a self-signed or private-CA certificate.
	DBCA string // MON_DB_CA
	// SQLitePath selects SQLite instead of MariaDB (single file, no DB server).
	SQLitePath string // MON_SQLITE_PATH, e.g. /data/monitoring.db
	// PublicURL is how browsers and agents reach the server, e.g.
	// https://monitor.home.lan. Used for the install command shown to the
	// user and for the CSRF Origin check.
	PublicURL string // MON_PUBLIC_URL
	// TrustProxy: take client IP and scheme from X-Forwarded-* headers.
	// Enable only when the server is reachable solely through a reverse proxy.
	TrustProxy bool // MON_TRUST_PROXY
	// Downloads is a directory of agent binaries served at /downloads/ so
	// hosts on an offline network can fetch the agent from the dashboard.
	Downloads string // MON_DOWNLOADS, default /app/downloads (ignored if missing)
	// SecretKey encrypts stored third-party passwords (Synology). Without
	// it NAS monitoring cannot be added. Losing it means re-entering them.
	SecretKey string // MON_SECRET_KEY, at least 16 characters

	// AgentListen is the separate agent port (enroll, push, downloads),
	// always HTTPS with a self-signed certificate the agents pin.
	AgentListen string // MON_AGENT_LISTEN, default ":8090"
	// AgentURL is how agents reach that port, used in the install command.
	// Default: https://<host of PublicURL or the browser>:<AgentPort>.
	AgentURL  string // MON_AGENT_URL
	AgentPort string // MON_AGENT_PORT: published port, default 8090
	// AgentAllow limits which addresses may use the agent port.
	// Empty allows all.
	AgentAllow []netip.Prefix // MON_AGENT_ALLOW, e.g. "192.168.1.0/24,10.0.0.5"
}

func ConfigFromEnv() (Config, error) {
	c := Config{
		Listen:     envOr("MON_LISTEN", ":8080"),
		DSN:        os.Getenv("MON_DB_DSN"),
		DBTLS:      os.Getenv("MON_DB_TLS"),
		DBCA:       os.Getenv("MON_DB_CA"),
		SQLitePath: os.Getenv("MON_SQLITE_PATH"),
		PublicURL:  strings.TrimRight(os.Getenv("MON_PUBLIC_URL"), "/"),
		Downloads:  envOr("MON_DOWNLOADS", "/app/downloads"),
		SecretKey:  os.Getenv("MON_SECRET_KEY"),

		AgentListen: envOr("MON_AGENT_LISTEN", ":8090"),
		AgentURL:    strings.TrimRight(os.Getenv("MON_AGENT_URL"), "/"),
		AgentPort:   envOr("MON_AGENT_PORT", "8090"),
	}
	// A typo must not silently leave proxy headers ignored (or trusted).
	if v := os.Getenv("MON_TRUST_PROXY"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			return c, fmt.Errorf("MON_TRUST_PROXY는 true 또는 false여야 합니다 (%q)", v)
		}
		c.TrustProxy = b
	}
	allow, err := parseAllow(os.Getenv("MON_AGENT_ALLOW"))
	if err != nil {
		return c, err
	}
	c.AgentAllow = allow
	if c.AgentURL != "" && !strings.HasPrefix(c.AgentURL, "https://") {
		return c, errors.New("MON_AGENT_URL은 https://로 시작해야 합니다 (수집 포트는 항상 HTTPS입니다)")
	}
	if c.SecretKey != "" && len(c.SecretKey) < 16 {
		return c, errors.New("MON_SECRET_KEY는 16자 이상이어야 합니다 (예: openssl rand -base64 32)")
	}
	if c.DSN == "" && c.SQLitePath == "" {
		return c, errors.New("MON_DB_DSN(MariaDB) 또는 MON_SQLITE_PATH(SQLite) 중 하나가 필요합니다")
	}
	if c.DSN != "" && c.SQLitePath != "" {
		return c, errors.New("MON_DB_DSN과 MON_SQLITE_PATH는 동시에 쓸 수 없습니다")
	}
	switch c.DBTLS {
	case "", "true", "skip-verify", "preferred", "false":
	default:
		return c, fmt.Errorf("MON_DB_TLS는 true, skip-verify, preferred, false 중 하나여야 합니다 (%q)", c.DBTLS)
	}
	return c, nil
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// parseAllow reads a comma/space separated list of CIDRs or single IPs.
func parseAllow(v string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, f := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == ';' }) {
		if p, err := netip.ParsePrefix(f); err == nil {
			out = append(out, p.Masked())
			continue
		}
		a, err := netip.ParseAddr(f)
		if err != nil {
			return nil, fmt.Errorf("MON_AGENT_ALLOW의 %q는 IP나 CIDR(예: 192.168.1.0/24)이 아닙니다", f)
		}
		out = append(out, netip.PrefixFrom(a, a.BitLen()))
	}
	return out, nil
}
