// Package whatsapp holds the WhatsApp admin routes (status, pair, cancel, SSE
// stream, QR image, logout, re-pair, reconnect).
//
// The handlers talk to the provider through the small Controller interface (the
// provider.Lifecycle and provider.Pairing methods plus a few read and
// cancel helpers) and never import whatsmeow or the provider/whatsapp package.
// Authentication and CSRF are supplied by the caller as a Guard; the QR code
// is only ever served behind it, over responses marked Cache-Control: no-store.
package whatsapp
