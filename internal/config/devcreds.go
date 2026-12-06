package config

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net"
	"net/netip"
	"strings"
)

// The development configuration (deploy/config.dev.yaml) publishes a bcrypt
// hash of a known password and a known AES key. They are public, so a server
// that uses them is open. Only their SHA-256 digests are kept here: startup
// refuses the values unless every listener is loopback-only.
const (
	devAdminHashDigest = "32330a5bbf200cb26091640c1956f67ea722be54eb5a95df8647ea5c31f0ef5f"
	devCryptoKeyDigest = "c8b50f09446fcc9c5d7d65232b96b00b4b2c3c5cbd91ce2de907cf725a72a079"
)

// devCredentialProblems reports use of the published development credentials
// on a listener that is not loopback-only.
func (c *Config) devCredentialProblems() []string {
	var used []string
	if digestEqual(c.Admin.PasswordHash.Reveal(), devAdminHashDigest) {
		used = append(used, "admin.password_hash")
	}
	for _, k := range c.Crypto.Keys {
		if digestEqual(k.Reveal(), devCryptoKeyDigest) {
			used = append(used, "crypto.keys")
			break
		}
	}
	if len(used) == 0 || c.loopbackOnly() {
		return nil
	}
	var p []string
	for _, path := range used {
		p = append(p, path+": is the published development value from deploy/config.dev.yaml; "+
			"generate your own (alert-relay hash-password, alert-relay gen-key) or bind server.listen and metrics.listen to loopback only")
	}
	return p
}

func digestEqual(value, wantHex string) bool {
	if value == "" {
		return false
	}
	sum := sha256.Sum256([]byte(value))
	want, err := hex.DecodeString(wantHex)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(sum[:], want) == 1
}

// LoopbackOnly reports whether every listener (server.listen and, when set,
// metrics.listen and admin.listen) binds a loopback address. The development-only commands
// (dev seed, dev demo) refuse to touch a database otherwise.
func (c *Config) LoopbackOnly() bool {
	return c.loopbackOnly()
}

// loopbackOnly reports whether every listener binds a loopback address.
func (c *Config) loopbackOnly() bool {
	if !loopbackListen(c.Server.Listen) {
		return false
	}
	if c.Admin.Listen != "" && !loopbackListen(c.Admin.Listen) {
		return false
	}
	return c.Metrics.Listen == "" || loopbackListen(c.Metrics.Listen)
}

func loopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}
