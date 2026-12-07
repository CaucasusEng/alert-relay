package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/pflag"
	"golang.org/x/term"

	"github.com/NoobforAl/alert-relay/internal/app"
	"github.com/NoobforAl/alert-relay/internal/config"
	"github.com/NoobforAl/alert-relay/internal/secrets"
)

const usageText = `Usage: alert-relay [command] [flags]

Commands:
  serve                     run the service (default)
  migrate up|status         apply pending database migrations / print the schema version
  hash-password             read a password from stdin and print its argon2id hash
  gen-key                   print a new random AES-256 encryption key (base64)
  secrets status|rotate     inspect / re-encrypt stored secrets (--dry-run)
  config check              load and validate the configuration, print it redacted
  healthcheck               GET /healthz on server.listen; exit 0 or 1
  version                   print the version
  dev seed                  DEV ONLY: create a Telegram connection and an Alertmanager endpoint with
                            a bearer secret (printed once) in the SQLite database; reads the bot token
                            from ALERT_RELAY_DEV_BOT_TOKEN, takes --chat-id (or ALERT_RELAY_DEV_CHAT_ID)
                            and --name; needs ALERT_RELAY_ALLOW_DEV=1; never use it against a production database
  dev demo [--reset]        DEV ONLY: fill the database with a demo dataset (endpoints named "Demo: ...",
                            ~60 deliveries over 7 days); idempotent, --reset recreates it; needs
                            ALERT_RELAY_ALLOW_DEV=1 and loopback listeners

Flags (serve, migrate, secrets, config check, healthcheck): --config <path> and one
--<dotted.key> flag per non-secret configuration key (for example
--queue.max_attempts=5). Secrets (database.dsn, admin.password_hash, crypto.keys,
metrics.token) are set through the file or ALERT_RELAY_* environment variables.
`

// usageError marks a mistake in the command line (exit code 2).
type usageError struct{ msg string }

func (e usageError) Error() string { return e.msg }

// run executes one command line and returns the process exit code.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	err := dispatch(ctx, args, stdin, stdout, stderr)
	if err == nil {
		return exitOK
	}
	if errors.Is(err, pflag.ErrHelp) {
		_, _ = io.WriteString(stdout, usageText)
		return exitOK
	}
	var ue usageError
	if errors.As(err, &ue) || isFlagError(err) {
		_, _ = fmt.Fprintf(stderr, "alert-relay: %v\n\n%s", err, usageText)
		return exitUsage
	}
	_, _ = fmt.Fprintf(stderr, "alert-relay: %v\n", err)
	return exitError
}

func isFlagError(err error) bool {
	m := err.Error()
	return strings.HasPrefix(m, "unknown flag") || strings.HasPrefix(m, "unknown shorthand flag") ||
		strings.HasPrefix(m, "invalid argument") || strings.HasPrefix(m, "flag needs an argument") ||
		strings.Contains(m, "unknown flag:")
}

func dispatch(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	cmd := "serve"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		cmd, args = args[0], args[1:]
	}
	switch cmd {
	case "version":
		_, _ = fmt.Fprintln(stdout, "alert-relay", version)
		return nil
	case "gen-key":
		return cmdGenKey(args, stdout, stderr)
	case "hash-password":
		return cmdHashPassword(args, stdin, stdout, stderr)
	case "serve":
		return withConfig("serve", args, stdout, func(cfg *config.Config) error { return cmdServe(ctx, cfg) })
	case "config":
		if len(args) == 0 || args[0] != "check" {
			return usageError{"config: expected the subcommand \"check\""}
		}
		return withConfig("config check", args[1:], stdout, func(cfg *config.Config) error {
			return app.ConfigCheck(cfg, stdout, stderr)
		})
	case "healthcheck":
		return withConfig("healthcheck", args, stdout, func(cfg *config.Config) error { return app.HealthCheck(ctx, cfg) })
	case "migrate":
		if len(args) == 0 || (args[0] != "up" && args[0] != "status") {
			return usageError{"migrate: expected \"up\" or \"status\""}
		}
		action := args[0]
		return withConfig("migrate", args[1:], stdout, func(cfg *config.Config) error {
			return app.Migrate(ctx, cfg, action, stdout)
		})
	case "secrets":
		if len(args) == 0 || (args[0] != "status" && args[0] != "rotate") {
			return usageError{"secrets: expected \"status\" or \"rotate\""}
		}
		action := args[0]
		var dryRun bool
		return withConfig("secrets", args[1:], stdout, func(cfg *config.Config) error {
			if action == "status" {
				return app.SecretsStatus(ctx, cfg, stdout)
			}
			return app.SecretsRotate(ctx, cfg, dryRun, stdout)
		}, func(fs *pflag.FlagSet) { fs.BoolVar(&dryRun, "dry-run", false, "report only; change nothing") })
	case "dev":
		if len(args) > 0 && args[0] == "demo" {
			return cmdDevDemo(ctx, args[1:], stdout, stderr)
		}
		if len(args) == 0 || args[0] != "seed" {
			return usageError{"dev: expected the subcommand \"seed\" or \"demo\" (development only)"}
		}
		return cmdDevSeed(ctx, args[1:], stdout, stderr)
	case "help":
		_, _ = io.WriteString(stdout, usageText)
		return nil
	}
	return usageError{fmt.Sprintf("unknown command %q", cmd)}
}

// withConfig parses the config flag set, loads the configuration and runs fn.
// extras register additional, non-config flags.
func withConfig(name string, args []string, stdout io.Writer, fn func(*config.Config) error, extras ...func(*pflag.FlagSet)) error {
	fs := config.NewFlagSet(name)
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
	showVersion := fs.Bool("version", false, "print the version and exit")
	for _, add := range extras {
		add(fs)
	}
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if *showVersion {
		_, _ = fmt.Fprintln(stdout, "alert-relay", version)
		return nil
	}
	if fs.NArg() > 0 {
		return usageError{fmt.Sprintf("%s: unexpected argument %q", name, fs.Arg(0))}
	}
	cfg, err := app.LoadConfig(fs)
	if err != nil {
		return err
	}
	return fn(cfg)
}

func cmdServe(ctx context.Context, cfg *config.Config) error {
	r, err := app.NewRunner(cfg, app.WithVersion(version))
	if err != nil {
		return err
	}
	return r.Run(ctx)
}

func cmdGenKey(args []string, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		return usageError{"gen-key takes no arguments"}
	}
	key, err := secrets.GenerateKey()
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stdout, key)
	_, _ = fmt.Fprintln(stderr, "Pick an id (lower-case letters and digits, for example k1) and set it next to the existing keys:")
	_, _ = fmt.Fprintln(stderr, "  ALERT_RELAY_CRYPTO__KEYS__K1=<key above>  ALERT_RELAY_CRYPTO__ACTIVE_KEY_ID=k1")
	return nil
}

func cmdHashPassword(args []string, stdin io.Reader, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		return usageError{"hash-password takes no arguments; the password is read from stdin"}
	}
	pw, err := readPassword(stdin, stderr)
	if err != nil {
		return err
	}
	hash, err := config.HashPassword(pw)
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintln(stdout, hash)
	return nil
}

// readPassword reads the password from stdin: with a prompt, no echo and a
// confirmation on a terminal; otherwise the first line of the stream.
func readPassword(stdin io.Reader, stderr io.Writer) (string, error) {
	if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) { // #nosec G115 -- fd fits in int
		fd := int(f.Fd()) // #nosec G115
		_, _ = fmt.Fprint(stderr, "Password: ")
		a, err := term.ReadPassword(fd)
		_, _ = fmt.Fprintln(stderr)
		if err != nil {
			return "", fmt.Errorf("read password: %w", err)
		}
		_, _ = fmt.Fprint(stderr, "Repeat password: ")
		b, err := term.ReadPassword(fd)
		_, _ = fmt.Fprintln(stderr)
		if err != nil {
			return "", fmt.Errorf("read password: %w", err)
		}
		if string(a) != string(b) {
			return "", errors.New("passwords do not match")
		}
		return checkPassword(string(a))
	}
	data, err := io.ReadAll(io.LimitReader(stdin, 4096))
	if err != nil {
		return "", fmt.Errorf("read password: %w", err)
	}
	line, _, _ := strings.Cut(string(data), "\n")
	return checkPassword(strings.TrimSuffix(line, "\r"))
}

func checkPassword(pw string) (string, error) {
	if pw == "" {
		return "", errors.New("the password is empty")
	}
	if len(pw) > 1024 {
		return "", errors.New("the password is longer than 1024 bytes")
	}
	return pw, nil
}
