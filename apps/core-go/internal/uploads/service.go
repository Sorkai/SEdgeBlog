// Package uploads executes business-authorized transfers inside the core.
package uploads

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/uploadtask"
)

type Service struct {
	DB           *database.Store
	Root         string
	Keyring      func(context.Context) (security.Keyring, error)
	PrivateCIDRs string
	locks        [64]sync.Mutex
}

type Request struct {
	Key     string
	Plan    uploadtask.Plan
	Source  string
	Secrets uploadtask.Secrets
	Expires time.Time
	// Guard rechecks the business actor and the durable worker lease before any
	// credential is read and again before the result is committed.
	Guard      func(context.Context) error
	Checkpoint func(context.Context, *uploadtask.BridgeCheckpoint) error
}

func failure(code, message string) error { return apierr.New(503, code, message) }

// bridge keeps credentials in memory for the duration of one upload. The HTTP
// client pins every resolved address and rejects private ranges, so a malicious
// endpoint cannot turn the core into an internal scanner.
type bridge struct {
	secrets        uploadtask.Secrets
	client         *http.Client
	deliveryClient *http.Client
	checkpoint     func(context.Context, uploadtask.BridgeCheckpoint) error
}

func (b bridge) Credentials(context.Context) (uploadtask.Secrets, error) { return b.secrets, nil }
func (b bridge) HTTPClient() *http.Client                                { return b.client }
func (b bridge) DeliveryHTTPClient() *http.Client {
	if b.deliveryClient != nil {
		return b.deliveryClient
	}
	return b.client
}
func (b bridge) Checkpoint(ctx context.Context, cp uploadtask.BridgeCheckpoint) error {
	if b.checkpoint == nil {
		return nil
	}
	return b.checkpoint(ctx, cp)
}

// Execute is idempotent per task key: the frozen intent digest is the business
// identity, and a repeated call returns the stored result instead of uploading
// the same object twice.
func (s *Service) Execute(ctx context.Context, v Request) (uploadtask.Result, error) {
	result := uploadtask.Result{}
	if v.Key == "" || v.Guard == nil || v.Source == "" {
		return result, errors.New("upload ownership required")
	}
	if !v.Expires.After(time.Now()) {
		return result, errors.New("upload credential expiry required")
	}
	hash := sha256.Sum256([]byte(v.Key))
	lock := &s.locks[int(hash[0])%len(s.locks)]
	lock.Lock()
	defer lock.Unlock()
	if e := v.Guard(ctx); e != nil {
		return result, e
	}
	// A recovered multipart checkpoint may grow; it does not change the intended object.
	intent := v.Plan
	if intent.Storage != nil {
		p := *intent.Storage
		p.Checkpoint = nil
		intent.Storage = &p
	}
	encoded, e := json.Marshal(intent)
	if e != nil {
		return result, e
	}
	intentHash := sha256.Sum256(encoded)
	intentDigest := hex.EncodeToString(intentHash[:])
	row, e := s.DB.One(ctx, "SELECT * FROM go_upload_tasks WHERE task_key=?", v.Key)
	if e != nil {
		return result, e
	}
	if row != nil {
		if row.String("intent_digest") != intentDigest {
			return result, errors.New("frozen upload intent changed")
		}
		if row.String("result_json") != "" {
			e = json.Unmarshal([]byte(row.String("result_json")), &result)
			return result, e
		}
	} else {
		if e = os.MkdirAll(s.Root, 0700); e != nil {
			return result, e
		}
		if _, e = s.DB.Exec(ctx, "INSERT INTO go_upload_tasks(task_key,intent_digest,created_at) VALUES(?,?,?)", v.Key, intentDigest, database.Now()); e != nil {
			return result, e
		}
	}
	if e = v.Guard(ctx); e != nil {
		return result, e
	}
	var checkpoint func(context.Context, uploadtask.BridgeCheckpoint) error
	if v.Checkpoint != nil {
		checkpoint = func(ctx context.Context, cp uploadtask.BridgeCheckpoint) error {
			return v.Checkpoint(ctx, &cp)
		}
	}
	allowPrivate := v.Plan.Storage != nil && v.Plan.Storage.Driver == "s3"
	execCtx, execCancel := context.WithDeadline(ctx, v.Expires)
	defer execCancel()
	result, runErr := uploadtask.Execute(execCtx, v.Plan, v.Source, s.Root, bridge{
		secrets:        v.Secrets,
		client:         storage.HTTPClient(allowPrivate, s.PrivateCIDRs),
		deliveryClient: storage.HTTPClient(false, s.PrivateCIDRs),
		checkpoint:     checkpoint,
	})
	if runErr == nil && result.Verified {
		if e = v.Guard(ctx); e != nil {
			return result, e
		}
		if encoded, marshalErr := json.Marshal(result); marshalErr == nil {
			_, e = s.DB.Exec(ctx, "UPDATE go_upload_tasks SET result_json=? WHERE task_key=?", string(encoded), v.Key)
			if e != nil {
				return result, e
			}
		}
		return result, nil
	}
	if result.ErrorCode == "" {
		result.ErrorCode = "UPLOAD_FAILED"
	}
	switch result.ErrorCode {
	case "OBJECT_MISMATCH":
		return result, &storage.ObjectMismatch{Message: "远端对象与素材版本不一致，请核对后重试"}
	case "UPLOAD_CANCELLED":
		return result, failure("UPLOAD_CANCELLED", "上传已取消")
	default:
		return result, failure("UPLOAD_VERIFICATION_PENDING", "上传结果尚未确认，请核对后重试")
	}
}
