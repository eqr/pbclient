package migrations

import (
	"context"

	"github.com/eqr/pbclient"
)

// Migration defines a reversible change applied through PocketBase using pbclient.
// Implementations must return a stable, sortable name (e.g. 20250121_add_users)
// and provide Up/Down hooks that perform the forward and rollback work.
type Migration interface {
	Name() string
	Up(ctx context.Context, client pbclient.AuthenticatedClient) error
	Down(ctx context.Context, client pbclient.AuthenticatedClient) error
}
