package uploadtask

import (
	"context"
	"net/http"
)

// Bridge is what the uploader needs from its host. In the merged runtime the
// host is the core process itself: credentials stay in memory, checkpoints are
// written straight to the asset ledger, and the HTTP client pins every host to
// a checked address.
type Bridge interface {
	Credentials(context.Context) (Secrets, error)
	Checkpoint(context.Context, BridgeCheckpoint) error
	HTTPClient() *http.Client
	DeliveryHTTPClient() *http.Client
}
