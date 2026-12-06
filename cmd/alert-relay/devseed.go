package main

import (
	"context"
	"fmt"
	"io"
	"os"

	"github.com/spf13/pflag"

	"github.com/NoobforAl/alert-relay/internal/app"
	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// Environment variables of the dev-only seed command. They are reserved names in
// internal/config (ALERT_RELAY_DEV_*), not configuration keys.
const (
	envDevBotToken = "ALERT_RELAY_DEV_BOT_TOKEN" // #nosec G101 -- an env var name, not a credential
	envDevChatID   = "ALERT_RELAY_DEV_CHAT_ID"
)

// cmdDevSeed implements "alert-relay dev seed". DEV ONLY: until the admin API
// exists it is the only way to get a working endpoint into a database. The bot
// token comes from the environment and is never printed; the generated bearer
// secret is printed exactly once.
func cmdDevSeed(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	// Refused unless explicitly allowed: the production binary ships this
	// command, and it writes endpoints and bot tokens into the database.
	// The variable is set by `make dev-seed` and the
	// tests, never in the image or the compose file.
	if err := requireAllowDev("dev seed"); err != nil {
		return err
	}
	var chatID, name, src string
	return withConfig("dev seed", args, stdout, func(cfg *config.Config) error {
		if chatID == "" {
			chatID = os.Getenv(envDevChatID)
		}
		if chatID == "" {
			return usageError{"dev seed: --chat-id (or " + envDevChatID + ") is required"}
		}
		token := os.Getenv(envDevBotToken)
		if token == "" {
			return usageError{"dev seed: set " + envDevBotToken + " to the Telegram bot token (it is never printed)"}
		}
		res, err := app.DevSeed(ctx, cfg, app.DevSeedOptions{Name: name, Source: domain.SourceKind(src), ChatID: chatID, BotToken: secrets.Secret(token)})
		if err != nil {
			return err
		}
		url := app.DevBaseURL(cfg) + res.Path
		_, _ = fmt.Fprintln(stderr, "DEV ONLY: seeded a development endpoint. Do not use this command or these values in production.")
		_, _ = fmt.Fprintf(stdout, "endpoint id: %s\n", res.EndpointID)
		_, _ = fmt.Fprintf(stdout, "url:         %s\n", url)
		_, _ = fmt.Fprintf(stdout, "secret:      %s   (bearer secret, shown once; the database stores it encrypted)\n", res.Secret)
		_, _ = fmt.Fprintf(stdout, "\ncurl -i -X POST %s \\\n  -H 'Authorization: Bearer %s' \\\n  -H 'Content-Type: application/json' \\\n  --data-binary @testdata/%s\n", url, res.Secret, sampleFixture(src))
		return nil
	}, func(fs *pflag.FlagSet) {
		fs.StringVar(&chatID, "chat-id", "", "Telegram chat id or @username (default $"+envDevChatID+")")
		fs.StringVar(&src, "source", "alertmanager", "endpoint source: alertmanager, grafana or auto")
		fs.StringVar(&name, "name", "dev", "name prefix of the seeded connection and endpoint")
	})
}

// requireAllowDev refuses a development-only command unless ALERT_RELAY_ALLOW_DEV=1.
func requireAllowDev(name string) error {
	if os.Getenv(config.EnvAllowDev) != "1" {
		return usageError{name + " is a development-only command: set " + config.EnvAllowDev + "=1 to run it (never in production)"}
	}
	return nil
}

// sampleFixture names a fixture matching the seeded source, for the curl hint.
func sampleFixture(src string) string {
	if src == "grafana" {
		return "grafana/firing.json"
	}
	return "alertmanager/v4_firing.json"
}
