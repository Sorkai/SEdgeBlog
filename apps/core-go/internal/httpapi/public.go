package httpapi

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/apierr"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/content"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/cryptox"
	"github.com/Sorkai/SEdgeBlog/apps/core-go/internal/database"
)

const (
	viewRateWindow = time.Minute
	viewRateMax    = 120
	viewCacheMax   = 10000
)

type viewRateEntry struct {
	at    time.Time
	count int
}

type viewLimiter struct {
	mu    sync.Mutex
	rates map[string]viewRateEntry
	seen  map[string]string
}

func rateLimitKey(raw string) string {
	ip := net.ParseIP(raw)
	if ip == nil {
		return raw
	}
	if v4 := ip.To4(); v4 != nil {
		return v4.String()
	}
	return ip.Mask(net.CIDRMask(64, 128)).String() + "/64"
}

func (l *viewLimiter) allow(key string, now time.Time) bool {
	key = rateLimitKey(key)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.rates == nil {
		l.rates = make(map[string]viewRateEntry)
	}
	entry, ok := l.rates[key]
	if ok && now.Sub(entry.at) < viewRateWindow {
		if entry.count >= viewRateMax {
			return false
		}
		entry.count++
		l.rates[key] = entry
		return true
	}
	if len(l.rates) >= viewCacheMax {
		for k, v := range l.rates {
			if now.Sub(v.at) >= viewRateWindow {
				delete(l.rates, k)
			}
		}
		if len(l.rates) >= viewCacheMax {
			// Evict the oldest entry so attackers exhausting the map cannot
			// cause a global 429 outage for new visitors.
			var oldestKey string
			var oldestAt time.Time
			first := true
			for k, v := range l.rates {
				if first || v.at.Before(oldestAt) {
					oldestKey, oldestAt, first = k, v.at, false
				}
			}
			if !first {
				delete(l.rates, oldestKey)
			}
		}
	}
	l.rates[key] = viewRateEntry{at: now, count: 1}
	return true
}

func (l *viewLimiter) hasSeen(subjectID, actor, day string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.seen[subjectID+"\x00"+actor] == day
}

func (l *viewLimiter) markSeen(subjectID, actor, day string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.seen == nil {
		l.seen = make(map[string]string)
	}
	key := subjectID + "\x00" + actor
	if _, exists := l.seen[key]; !exists && len(l.seen) >= viewCacheMax {
		for k, d := range l.seen {
			if d != day {
				delete(l.seen, k)
			}
		}
		if len(l.seen) >= viewCacheMax {
			return
		}
	}
	l.seen[key] = day
}

func (a *App) ip(r *http.Request) string {
	if a.options.ClientIP != nil {
		return a.options.ClientIP(r)
	}
	return "direct"
}
func (a *App) registerPublic() {
	a.route("POST /api/public/visitor", false, func(r *http.Request) (response, error) {
		if e := a.Interactions.RateLimit(r.Context(), "visitor:"+cryptox.SHA256(rateLimitKey(a.ip(r))), 60, 600); e != nil {
			return response{}, e
		}
		token, e := a.Interactions.NewVisitor(r.Context())
		return response{Data: map[string]string{"token": token}, Status: 201}, e
	})
	a.route("GET /api/public/subjects/{id}", false, func(r *http.Request) (response, error) {
		id := r.PathValue("id")
		public, e := a.Content.PublicSubject(r.Context(), id)
		if e != nil {
			return response{}, e
		}
		liked := false
		sequence := int64(0)
		if token := r.Header.Get("X-Visitor-Token"); token != "" {
			actor, e := a.Interactions.Actor(r.Context(), token)
			if e != nil {
				return response{}, e
			}
			row, e := a.DB.One(r.Context(), "SELECT liked,sequence FROM reactions WHERE subject_id=? AND actor=?", id, actor)
			if e != nil {
				return response{}, e
			}
			if row != nil {
				liked, sequence = row.Bool("liked"), row.Int("sequence")
			}
		}
		snapshot, e := a.Content.Snapshot(r.Context(), id)
		return response{Data: map[string]any{"snapshot": snapshot, "commentEnabled": public["commentEnabled"], "liked": liked, "likeSequence": sequence}}, e
	})
	a.route("GET /api/public/subjects/{id}/comments", false, func(r *http.Request) (response, error) {
		id := r.PathValue("id")
		if _, e := a.Content.PublicSubject(r.Context(), id); e != nil {
			return response{}, e
		}
		page, e := a.Content.CommentPage(r.Context(), id, r.URL.Query().Get("cursor"), content.CommentPageLimit)
		if e != nil {
			return response{}, e
		}
		return response{Data: page}, nil
	})
	a.route("POST /api/public/subjects/{id}/comments", false, func(r *http.Request) (response, error) {
		if e := a.Interactions.RateLimit(r.Context(), "comment-ip:"+cryptox.SHA256(rateLimitKey(a.ip(r))), 120, 600); e != nil {
			return response{}, e
		}
		actor, e := a.Interactions.Actor(r.Context(), r.Header.Get("X-Visitor-Token"))
		if e != nil {
			return response{}, e
		}
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		data, repeated, e := a.Interactions.AddComment(r.Context(), r.PathValue("id"), actor, raw)
		status := 201
		if repeated {
			status = 200
		}
		return response{Data: data, Status: status}, e
	})
	a.route("GET /api/public/operations/{id}", false, func(r *http.Request) (response, error) {
		actor, e := a.Interactions.Actor(r.Context(), r.Header.Get("X-Visitor-Token"))
		if e != nil {
			return response{}, e
		}
		row, e := a.DB.One(r.Context(), "SELECT result FROM operations WHERE actor=? AND operation_id=?", actor, r.PathValue("id"))
		if e != nil {
			return response{}, e
		}
		if row == nil {
			return response{}, apierr.New(404, "OPERATION_NOT_FOUND", "尚未找到这次提交，请使用原内容重试")
		}
		var value map[string]any
		if e = json.Unmarshal([]byte(row.String("result")), &value); e != nil {
			return response{}, e
		}
		if id, ok := value["commentId"].(string); ok && id != "" {
			c, e := a.DB.One(r.Context(), "SELECT status FROM comments WHERE id=?", id)
			if e != nil {
				return response{}, e
			}
			if c != nil {
				value["status"] = c.String("status")
			}
		}
		return response{Data: value}, nil
	})
	a.route("PUT /api/public/subjects/{id}/like", false, func(r *http.Request) (response, error) {
		if e := a.Interactions.RateLimit(r.Context(), "like-ip:"+cryptox.SHA256(rateLimitKey(a.ip(r))), 120, 600); e != nil {
			return response{}, e
		}
		actor, e := a.Interactions.Actor(r.Context(), r.Header.Get("X-Visitor-Token"))
		if e != nil {
			return response{}, e
		}
		raw, e := body(r)
		if e != nil {
			return response{}, e
		}
		data, e := a.Interactions.Like(r.Context(), r.PathValue("id"), actor, raw)
		return response{Data: data}, e
	})
	a.route("POST /api/public/subjects/{id}/view", false, func(r *http.Request) (response, error) {
		if !a.viewGuard.allow(a.ip(r), time.Now()) {
			return response{}, apierr.New(429, "RATE_LIMIT", "操作过于频繁，请稍后再试")
		}
		id := r.PathValue("id")
		if _, e := a.Content.PublicSubject(r.Context(), id); e != nil {
			return response{}, e
		}
		actor, e := a.Interactions.Actor(r.Context(), r.Header.Get("X-Visitor-Token"))
		if e != nil {
			return response{}, e
		}
		day := database.Now()[:10]
		if !a.viewGuard.hasSeen(id, actor, day) {
			e = a.DB.Tx(r.Context(), func(ctx context.Context) error {
				changed, e := a.DB.Exec(ctx, "INSERT OR IGNORE INTO views VALUES(?,?,?)", id, actor, day)
				if e != nil {
					return e
				}
				n, e := changed.RowsAffected()
				if e != nil {
					return e
				}
				if n > 0 {
					_, e = a.DB.Exec(ctx, "INSERT OR IGNORE INTO snapshot_dirty VALUES(1,?)", time.Now().UnixMilli())
				}
				return e
			})
			if e != nil {
				return response{}, e
			}
			a.viewGuard.markSeen(id, actor, day)
		}
		snapshot, e := a.Content.Snapshot(r.Context(), id)
		if e != nil {
			return response{}, e
		}
		return response{Data: map[string]any{"views": snapshot.Views}}, nil
	})
}
