package whatsapp

import (
	wap "github.com/NoobforAl/alert-relay/internal/provider/whatsapp"
)

// The real provider satisfies the Controller the handlers depend on.
var _ Controller = (*wap.Provider)(nil)
