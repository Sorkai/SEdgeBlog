package httpapi

import (
	"context"
	"errors"
	"net/http"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/contracts"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/security"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/updater"
)

// UpdateOptions is the core's whole view of the update sidecar. Version and
// Repository are static build information; the client is nil when the sidecar
// socket was not configured.
type UpdateOptions struct {
	Client     *updater.Client
	Version    string
	Repository string
}

func (a *App) updateStatus(ctx context.Context) (any, error) {
	out := map[string]any{
		"managed":    false,
		"current":    a.options.Updates.Version,
		"repository": a.options.Updates.Repository,
		"latest":     nil,
		"available":  false,
		"checkedAt":  nil,
		"run":        nil,
		"message":    "更新边车未启动，博客写作与发布不受影响",
	}
	if a.options.Updates.Client == nil {
		return out, nil
	}
	status, e := a.options.Updates.Client.Status(ctx)
	if e != nil {
		if errors.Is(e, updater.Unavailable) {
			return out, nil
		}
		return nil, apierr.New(503, "UPDATER_UNAVAILABLE", "更新服务暂时不可用，请稍后重试")
	}
	out["managed"] = true
	out["message"] = ""
	if status.Current != "" {
		out["current"] = status.Current
	}
	if status.Latest != "" {
		out["latest"] = status.Latest
	}
	out["available"] = status.Available
	if status.CheckedAt != "" {
		out["checkedAt"] = status.CheckedAt
	}
	if status.Run != nil {
		out["run"] = status.Run
	}
	return out, nil
}

func (a *App) registerUpdates() {
	a.route("GET /api/admin/updates/status", true, func(r *http.Request) (response, error) {
		p := security.FromContext(r.Context())
		if e := a.updateOwnerGuard(r.Context(), p, false); e != nil {
			return response{}, e
		}
		value, e := a.updateStatus(r.Context())
		return response{Data: value, Status: 200}, e
	})
	a.route("POST /api/admin/updates/check", true, func(r *http.Request) (response, error) {
		p := security.FromContext(r.Context())
		if e := a.updateOwnerGuard(r.Context(), p, false); e != nil {
			return response{}, e
		}
		if a.options.Updates.Client == nil {
			return response{}, apierr.New(409, "UPDATE_NOT_MANAGED", "更新边车未启动，请先在服务器启动 sedge-updater")
		}
		ctx, cancel := context.WithTimeout(r.Context(), updater.LongDeadline)
		defer cancel()
		result, e := a.options.Updates.Client.Check(ctx)
		if e != nil {
			var failure *updater.Error
			if errors.As(e, &failure) {
				return response{}, apierr.New(409, failure.Code, failure.Message)
			}
			return response{}, apierr.New(503, "UPDATER_UNAVAILABLE", "更新边车未响应，请稍后重试")
		}
		return response{Data: result, Status: 200}, nil
	})
	a.route("POST /api/admin/updates/apply", true, func(r *http.Request) (response, error) {
		p := security.FromContext(r.Context())
		if e := a.updateOwnerGuard(r.Context(), p, true); e != nil {
			return response{}, e
		}
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		o, e := contracts.ParseObject("UpdateApplyInputSchema", raw)
		if e != nil {
			return response{}, e
		}
		tag, _ := contracts.Get(o, "tag").(string)
		if a.options.Updates.Client == nil {
			return response{}, apierr.New(409, "UPDATE_NOT_MANAGED", "更新边车未启动，请先在服务器启动 sedge-updater")
		}
		ctx, cancel := context.WithTimeout(r.Context(), updater.LongDeadline)
		defer cancel()
		run, e := a.options.Updates.Client.Apply(ctx, tag)
		if e != nil {
			var failure *updater.Error
			if errors.As(e, &failure) {
				return response{}, apierr.New(409, failure.Code, failure.Message)
			}
			return response{}, apierr.New(503, "UPDATER_UNAVAILABLE", "更新边车未响应，请稍后重试")
		}
		return response{Data: run, Status: 202}, nil
	})
	a.route("GET /api/admin/updates/runs/{id}", true, func(r *http.Request) (response, error) {
		p := security.FromContext(r.Context())
		if e := a.updateOwnerGuard(r.Context(), p, false); e != nil {
			return response{}, e
		}
		if a.options.Updates.Client == nil {
			return response{}, apierr.New(409, "UPDATE_NOT_MANAGED", "更新边车未启动，请先在服务器启动 sedge-updater")
		}
		ctx, cancel := context.WithTimeout(r.Context(), updater.LongDeadline)
		defer cancel()
		run, e := a.options.Updates.Client.Run(ctx, r.PathValue("id"))
		if e != nil {
			var failure *updater.Error
			if errors.As(e, &failure) {
				return response{}, apierr.New(409, failure.Code, failure.Message)
			}
			return response{}, apierr.New(503, "UPDATER_UNAVAILABLE", "更新边车未响应，请稍后重试")
		}
		return response{Data: run, Status: 200}, nil
	})
}

// updateOwnerGuard keeps updates a site-owner decision and requires a fresh
// step-up immediately before the destructive action.
func (a *App) updateOwnerGuard(ctx context.Context, p *security.Principal, step bool) error {
	if p == nil {
		return apierr.New(401, "AUTH_REQUIRED", "请先登录")
	}
	fresh, e := a.Security.Recheck(ctx, p)
	if e != nil {
		return e
	}
	if fresh.Role != "owner" || fresh.AgentGrantID != "" {
		return apierr.New(403, "OWNER_REQUIRED", "请由站点所有者操作")
	}
	if step {
		return a.Security.RequireStepUp(ctx, fresh)
	}
	return nil
}
