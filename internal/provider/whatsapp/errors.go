package whatsapp

// StateError is returned by the manager for requests that conflict with its
// current state. ErrorCode lets the admin API map it without importing this
// package: "conflict" (HTTP 409) or "unavailable" (HTTP 503).
type StateError struct {
	code string
	msg  string
}

// Error implements error.
func (e *StateError) Error() string { return e.msg }

// ErrorCode returns the admin API error code ("conflict" or "unavailable").
func (e *StateError) ErrorCode() string { return e.code }

// Sentinel state errors; compare with errors.Is.
var (
	// ErrNotStarted: Start has not run (or Stop already did).
	ErrNotStarted = &StateError{code: "unavailable", msg: "whatsapp provider is not running"}
	// ErrAlreadyPaired: a device is linked; log out before pairing again.
	ErrAlreadyPaired = &StateError{code: "conflict", msg: "a WhatsApp device is already linked; log out first"}
	// ErrNotLinked: the operation needs a linked device.
	ErrNotLinked = &StateError{code: "conflict", msg: "no WhatsApp device is linked"}
	// ErrOwnedByOtherInstance: another instance holds the single-instance lock.
	ErrOwnedByOtherInstance = &StateError{code: "conflict", msg: "another instance owns the WhatsApp session"}
	// ErrPairingActive: the requested operation cannot run while pairing.
	ErrPairingActive = &StateError{code: "conflict", msg: "a pairing session is in progress"}
)
