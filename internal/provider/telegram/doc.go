// Package telegram is the Telegram Bot API provider adapter.
//
// It implements provider.Provider, provider.DialectResolver,
// provider.RateLimited and provider.ConnectionVerifier. The only outbound
// endpoint is the fixed, operator-configured Bot API base URL: no URL is ever
// taken from alert data or destination config, redirects are not followed and
// response bodies are size-limited. The bot token travels only in the request
// path, is never logged, and is scrubbed from every error the package returns.
package telegram
