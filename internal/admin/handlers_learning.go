package admin

import (
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/moying/agenthub/internal/learning"
)

const reviewPath = "/admin/api/v1/learning"
const reviewCookie = "agenthub_review"

// 管理令牌只授权访问后台。禁止通过 URL、管理角色或自报的用户 ID 指定回顾归属。
func (s *Server) handleLearning(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	svc := s.opts.Learning
	status := svc.Status()
	if r.Method != http.MethodGet && r.Header.Get("X-Requested-With") != "agenthub" {
		writeError(w, 403, "缺少 CSRF 头")
		return
	}
	if svc == nil {
		if r.Method == http.MethodGet {
			writeJSON(w, 200, status)
		} else {
			writeError(w, 503, "个人回顾尚未接入")
		}
		return
	}
	set := func(value string, seconds int) {
		http.SetCookie(w, &http.Cookie{Name: reviewCookie, Value: value, Path: reviewPath, MaxAge: seconds, HttpOnly: true, SameSite: http.SameSiteStrictMode, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https"})
	}
	cookie, _ := r.Cookie(reviewCookie)
	var session string
	if cookie != nil {
		session = cookie.Value
	}
	if r.URL.Path == reviewPath+"/bind" {
		var req struct {
			Code string `json:"code"`
		}
		if decode(r, &req) != nil {
			writeError(w, 400, "请填写绑定码")
			return
		}
		value, err := svc.Bind(ctx, strings.TrimSpace(req.Code))
		if err != nil {
			writeError(w, 403, "绑定码无效或已过期，请重新私聊发送 /review bind")
			return
		}
		set(value, 43200)
		writeJSON(w, 200, map[string]bool{"bound": true})
		return
	}
	if r.URL.Path == reviewPath+"/logout" {
		set("", -1)
		if err := svc.Logout(ctx, session); err != nil {
			writeError(w, 500, "无法注销回顾会话")
			return
		}
		writeJSON(w, 200, map[string]bool{"bound": false})
		return
	}
	user, err := svc.Authenticate(ctx, session)
	if err != nil {
		if r.Method == http.MethodGet {
			status["bound"] = false
			writeJSON(w, 200, status)
		} else {
			writeError(w, 403, "请先绑定本人私聊")
		}
		return
	}
	status["bound"] = true
	switch {
	case r.Method == http.MethodGet:
		status["settings"] = user.Settings
		if r.URL.Query().Get("filter") != "settings" {
			var page learning.Page
			page, err = svc.List(ctx, user, r.URL.Query().Get("filter"), r.URL.Query().Get("conversation"), queryInt(r, "offset", 0))
			status["page"] = page
		}
	case r.URL.Path == reviewPath+"/settings":
		var req learning.Settings
		if decode(r, &req) != nil {
			writeError(w, 400, "请检查提醒设置")
			return
		}
		err = svc.Update(ctx, user, req)
	default:
		var req learning.Edit
		id, e := strconv.ParseInt(r.PathValue("id"), 10, 64)
		if e != nil || decode(r, &req) != nil {
			writeError(w, 400, "请检查经验编号和版本")
			return
		}
		err = svc.Edit(ctx, user, id, req, r.Method == http.MethodDelete)
	}
	switch {
	case errors.Is(err, learning.ErrConflict):
		writeError(w, 409, err.Error())
	case errors.Is(err, learning.ErrInvalid):
		writeError(w, 400, err.Error())
	case err != nil:
		writeError(w, 500, "个人回顾暂时不可用")
	default:
		writeJSON(w, 200, status)
	}
}
