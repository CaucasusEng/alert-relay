package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/provider/telegram"
	"github.com/NoobforAl/alert-relay/internal/secrets"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// DevSeedOptions configures DevSeed. It exists only for local development and
// the end-to-end tests: until the admin API lands there is no other way
// to create an endpoint.
type DevSeedOptions struct {
	// Name prefixes the connection and endpoint names (default "dev").
	Name string
	// Source is the endpoint's source: "alertmanager" (default), "grafana" or
	// "auto" (detect per request).
	Source domain.SourceKind
	// ChatID is the Telegram destination chat (numeric id or @username).
	ChatID string
	// BotToken is the Telegram bot token. It is encrypted into the connection
	// row and never returned or printed.
	BotToken secrets.Secret
}

// DevSeedResult describes what DevSeed created.
type DevSeedResult struct {
	ConnectionID string
	EndpointID   string
	// Path is the ingest path, "/webhook/telegram/<endpoint id>".
	Path string
	// Secret is the bearer secret in plaintext. It is only available here: the
	// database keeps it encrypted. Show it to the user once.
	Secret string
}

// DevSeed inserts a Telegram connection (bot token encrypted with the active
// key), an endpoint (Alertmanager by default, see DevSeedOptions.Source) with bearer authentication and a freshly
// generated secret into the configured SQLite database, migrating it first.
// It is a development and test helper; production endpoints are created through
// the admin API.
func DevSeed(ctx context.Context, cfg *config.Config, opts DevSeedOptions) (DevSeedResult, error) {
	if opts.BotToken == "" {
		return DevSeedResult{}, errors.New("a bot token is required (ALERT_RELAY_DEV_BOT_TOKEN)")
	}
	src := opts.Source
	if src == "" {
		src = domain.SourceAlertmanager
	}
	switch src {
	case domain.SourceAlertmanager, domain.SourceGrafana, domain.SourceAuto:
	default:
		return DevSeedResult{}, fmt.Errorf("unknown source %q (want alertmanager, grafana or auto)", src)
	}
	name := opts.Name
	if name == "" {
		name = "dev"
	}
	dest, err := json.Marshal(map[string]string{"chat_id": opts.ChatID})
	if err != nil {
		return DevSeedResult{}, fmt.Errorf("encode destination: %w", err)
	}
	if _, err := telegram.ParseConfig(dest); err != nil {
		return DevSeedResult{}, fmt.Errorf("chat id: %w", err)
	}

	box, err := boxFromConfig(cfg)
	if err != nil {
		return DevSeedResult{}, err
	}

	st, err := openStore(ctx, cfg)
	if err != nil {
		return DevSeedResult{}, err
	}
	defer func() { _ = st.Close() }() //nolint:contextcheck // Close uses its own bounded context
	if err := st.Migrate(ctx); err != nil {
		return DevSeedResult{}, err
	}

	now := time.Now().UTC()
	connID := domain.NewID()
	keyID, blob, err := box.Seal([]byte(opts.BotToken.Reveal()), secrets.SecretAAD("connections", "secret_blob", connID))
	if err != nil {
		return DevSeedResult{}, fmt.Errorf("encrypt bot token: %w", err)
	}
	conn := domain.Connection{
		ID: connID, OwnerID: domain.DefaultOwnerID, Provider: "telegram", Name: name + "-telegram",
		Config: json.RawMessage(`{}`), Secret: domain.EncryptedSecret{KeyID: keyID, Blob: blob},
		Hint: hint(opts.BotToken.Reveal()), CreatedAt: now, UpdatedAt: now,
	}
	if err := st.Connections().Create(ctx, conn); err != nil {
		return DevSeedResult{}, seedError("create connection", err)
	}

	var idb [16]byte
	if _, err := rand.Read(idb[:]); err != nil {
		return DevSeedResult{}, fmt.Errorf("generate endpoint id: %w", err)
	}
	epID := hex.EncodeToString(idb[:])
	ep := domain.Endpoint{
		ID: epID, OwnerID: domain.DefaultOwnerID, Name: name + "-" + string(src),
		Source: src, Service: "telegram", ConnectionID: connID,
		Destination: dest, Enabled: true, Auth: domain.EndpointAuth{Mode: domain.AuthBearer},
		CreatedAt: now, UpdatedAt: now,
	}
	if err := st.Endpoints().Create(ctx, ep); err != nil {
		return DevSeedResult{}, seedError("create endpoint", err)
	}

	var sb [32]byte
	if _, err := rand.Read(sb[:]); err != nil {
		return DevSeedResult{}, fmt.Errorf("generate secret: %w", err)
	}
	secret := base64.RawURLEncoding.EncodeToString(sb[:])
	secID := domain.NewID()
	skeyID, sblob, err := box.Seal([]byte(secret), secrets.SecretAAD("endpoint_secrets", "secret_blob", secID))
	if err != nil {
		return DevSeedResult{}, fmt.Errorf("encrypt endpoint secret: %w", err)
	}
	err = st.Secrets().Rotate(ctx, domain.EndpointSecret{
		ID: secID, EndpointID: epID, Label: "primary",
		Enc: domain.EncryptedSecret{KeyID: skeyID, Blob: sblob}, Hint: hint(secret), CreatedAt: now,
	}, time.Time{})
	if err != nil {
		return DevSeedResult{}, seedError("store endpoint secret", err)
	}
	return DevSeedResult{ConnectionID: connID, EndpointID: epID, Path: "/webhook/telegram/" + epID, Secret: secret}, nil
}

// DevBaseURL returns the URL a developer would curl: server.public_url, else
// http://localhost:<port> of server.listen.
func DevBaseURL(cfg *config.Config) string {
	if u := strings.TrimRight(cfg.Server.PublicURL, "/"); u != "" {
		return u
	}
	host, port, err := net.SplitHostPort(cfg.Server.Listen)
	if err != nil {
		return "http://localhost:8080"
	}
	if host == "" || host == "0.0.0.0" || host == "::" {
		host = "localhost"
	}
	return "http://" + net.JoinHostPort(host, port)
}

func hint(s string) string {
	if len(s) <= 4 {
		return s
	}
	return s[len(s)-4:]
}

func seedError(op string, err error) error {
	if errors.Is(err, store.ErrConflict) {
		return fmt.Errorf("%s: a row with this name already exists (already seeded? use another --name or delete the database): %w", op, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}
