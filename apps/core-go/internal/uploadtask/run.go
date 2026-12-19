package uploadtask

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/archiveio"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/build"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/providers"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/storage"
)

var digestPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Execute runs one upload plan in the calling process. The source file is copied
// into a private work directory, the plan is executed exactly once, and the
// result is returned to the ledger owner. There is no child process and no
// secret ever leaves memory.
func Execute(ctx context.Context, plan Plan, source, workRoot string, bridge Bridge) (Result, error) {
	if plan.SchemaVersion != 1 {
		return Result{SchemaVersion: 1, ErrorCode: "UPLOAD_FAILED"}, errors.New("upload plan invalid")
	}
	if bridge == nil {
		return Result{SchemaVersion: 1, ErrorCode: "UPLOAD_FAILED"}, errors.New("upload bridge required")
	}
	root, err := os.MkdirTemp(workRoot, "upload-")
	if err != nil {
		return Result{SchemaVersion: 1, ErrorCode: "UPLOAD_FAILED"}, err
	}
	defer os.RemoveAll(root)
	role := "source.bin"
	if plan.Provider != nil {
		role = "artifact.zip"
	}
	reconcileOnly := plan.Provider == nil && plan.Storage != nil && plan.Storage.ReconcileOnly
	var inputDigest string
	var manifest inputManifest
	if !reconcileOnly {
		target := filepath.Join(root, role)
		size, digest, copyErr := copyAndDigestFile(source, target)
		if copyErr != nil {
			return Result{SchemaVersion: 1, ErrorCode: "UPLOAD_FAILED"}, copyErr
		}
		inputDigest = digest
		manifest = inputManifest{role: {Role: role, Size: size, SHA256: inputDigest}}
	}
	secrets, err := bridge.Credentials(ctx)
	if err != nil {
		return Result{SchemaVersion: 1, ErrorCode: "UPLOAD_FAILED"}, err
	}
	result, err := execute(ctx, plan, secrets, root, inputDigest, manifest, bridge)
	if err != nil {
		if result.ErrorCode == "" {
			result.ErrorCode = "UPLOAD_FAILED"
		}
		var mismatch *storage.ObjectMismatch
		if errors.As(err, &mismatch) {
			result.ErrorCode = "OBJECT_MISMATCH"
		}
		if ctx.Err() != nil {
			result.ErrorCode = "UPLOAD_CANCELLED"
		}
	}
	return result, err
}

type inputFile struct {
	Role   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type inputManifest map[string]inputFile

const maxUploadSourceBytes int64 = 600 << 20

func copyAndDigestFile(source, target string) (int64, string, error) {
	in, err := os.Open(source)
	if err != nil {
		return 0, "", err
	}
	defer in.Close()
	info, err := in.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxUploadSourceBytes {
		return 0, "", errors.New("upload source invalid")
	}
	out, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return 0, "", err
	}
	hash := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(out, hash), io.LimitReader(in, maxUploadSourceBytes+1))
	if copyErr == nil && (written <= 0 || written > maxUploadSourceBytes || written != info.Size()) {
		copyErr = errors.New("upload source invalid")
	}
	if copyErr == nil {
		copyErr = out.Sync()
	}
	closeErr := out.Close()
	if copyErr != nil {
		_ = os.Remove(target)
		return 0, "", copyErr
	}
	if closeErr != nil {
		_ = os.Remove(target)
		return 0, "", closeErr
	}
	return written, hex.EncodeToString(hash.Sum(nil)), nil
}

func execute(ctx context.Context, plan Plan, secrets Secrets, root, inputDigest string, manifest inputManifest, bridge Bridge) (Result, error) {
	result := Result{SchemaVersion: 1}
	clientHTTP := bridge.HTTPClient()
	if clientHTTP == nil {
		return result, errors.New("upload HTTP client required")
	}
	defer clientHTTP.CloseIdleConnections()
	if plan.Operation == "cloudflare-assets" || plan.Operation == "edgeone-assets" {
		if plan.Provider == nil || plan.Storage != nil || plan.Provider.Operation != plan.Operation {
			return result, errors.New("upload plan invalid")
		}
		if _, ok := manifest["artifact.zip"]; !ok {
			return result, errors.New("upload artifact missing")
		}
		directory := filepath.Join(root, "artifact")
		if _, e := archiveio.ExtractZip(filepath.Join(root, "artifact.zip"), directory, archiveio.ArtifactLimits, true); e != nil {
			return result, e
		}
		files, e := build.Inventory(directory)
		if e != nil {
			return result, e
		}
		if len(files) != len(plan.Provider.Files) {
			return result, errors.New("upload artifact inventory mismatch")
		}
		known := map[string]build.File{}
		for _, f := range files {
			known[f.Path] = f
		}
		seen := map[string]bool{}
		for _, f := range plan.Provider.Files {
			if seen[f.Path] || known[f.Path] != f {
				return result, errors.New("upload artifact inventory mismatch")
			}
			seen[f.Path] = true
		}
		providerPlan := *plan.Provider
		providerPlan.Directory = directory
		client := providers.Client{HTTP: clientHTTP}
		receipt, e := client.DirectTransfer(ctx, providerPlan, secrets.Provider)
		result.Manifest = receipt.Manifest
		result.Verified = receipt.Verified
		return result, e
	}
	if plan.Operation != "storage-object" || plan.Storage == nil || plan.Provider != nil {
		return result, errors.New("upload operation invalid")
	}
	p := plan.Storage
	if p.Driver != "oss" && p.Driver != "cos" && p.Driver != "s3" {
		return result, errors.New("upload driver invalid")
	}
	if p.Identity != storage.Identity(p.Driver, p.Config) || p.Expected.Owner == "" || !digestPattern.MatchString(p.Expected.SHA256) || p.Expected.Size < 0 || p.Expected.Size > 200<<20 {
		return result, errors.New("upload storage identity invalid")
	}
	cfg := p.Config
	if p.Driver == "oss" && !strings.Contains(cfg.Endpoint, "://") {
		cfg.Endpoint = "https://" + cfg.Endpoint
	}
	if !strings.HasPrefix(cfg.Endpoint, "https://") {
		return result, errors.New("upload endpoint must be HTTPS")
	}
	if p.VerifyDelivery && !strings.HasPrefix(p.URL, "https://") {
		return result, errors.New("upload delivery must be HTTPS")
	}
	driver, e := storage.CloudDriver(p.Driver, cfg, secrets.Storage, clientHTTP)
	if e != nil {
		return result, e
	}
	deliveryHTTP := bridge.DeliveryHTTPClient()
	if deliveryHTTP == nil {
		deliveryHTTP = clientHTTP
	} else if deliveryHTTP != clientHTTP {
		defer deliveryHTTP.CloseIdleConnections()
	}
	adapter := &storage.ManagedStorage{Identity: p.Identity, Prefix: cfg.Prefix, PublicURL: cfg.PublicBaseURL, Driver: driver, DeliveryClient: deliveryHTTP}
	present, e := adapter.Inspect(ctx, p.Key, p.Expected)
	if e != nil {
		return result, e
	}
	if !present {
		if p.ReconcileOnly {
			return result, &storage.ObjectMismatch{Message: "尚未找到完整的远端版本，可以重试补齐"}
		}
		if inputDigest != p.Expected.SHA256 {
			return result, &storage.ObjectMismatch{Message: "本地源文件摘要与上传意图不一致"}
		}
		var old json.RawMessage
		if p.Checkpoint != nil {
			old, e = json.Marshal(p.Checkpoint)
			if e != nil {
				return result, e
			}
		}
		e = adapter.Write(ctx, p.Key, filepath.Join(root, "source.bin"), p.Expected, old, func(cp storage.Checkpoint) error {
			checkpoint := BridgeCheckpoint{SchemaVersion: 1, InputDigest: inputDigest, Identity: cp.Identity, Digest: cp.SHA256, ObjectKey: cp.Key, UploadID: cp.UploadID, Parts: []BridgePart{}}
			for _, part := range cp.Parts {
				checkpoint.Parts = append(checkpoint.Parts, BridgePart{part.Number, part.ETag})
			}
			if e := bridge.Checkpoint(ctx, checkpoint); e != nil {
				return e
			}
			result.Checkpoint = &cp
			return nil
		})
		if e != nil {
			return result, e
		}
		present, e = adapter.Inspect(ctx, p.Key, p.Expected)
		if e != nil {
			return result, e
		}
		if !present {
			return result, errors.New("uploaded object verification pending")
		}
	}
	if p.VerifyDelivery {
		if e = adapter.VerifyDelivery(ctx, p.URL, p.Expected, p.Download); e != nil {
			return result, e
		}
	}
	result.Verified = true
	return result, nil
}
