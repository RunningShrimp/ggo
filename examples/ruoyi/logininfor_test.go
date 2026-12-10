package main

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ggo-framework/ggo/testkit"
)

// pollLogininfor 轮询登录日志列表直到 cond 成立（异步队列落库有延迟，deadline 内每 20ms 查一次）。
func pollLogininfor(t *testing.T, ta *testkit.TestApp, token, query string, cond func(*TableR[LogininforR]) bool) *TableR[LogininforR] {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last *TableR[LogininforR]
	for {
		var tbl TableR[LogininforR]
		ta.Get("/monitor/logininfor/list"+query).
			Header("Authorization", "Bearer "+token).
			Do().AssertStatus(200).Decode(&tbl)
		last = &tbl
		if cond(last) {
			return last
		}
		if time.Now().After(deadline) {
			t.Fatalf("poll timeout for %q: total=%d rows=%d", query, last.Total, len(last.Rows))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// removeLoginHookRows 清掉取 token 那次登录由钩子异步写入的行（info_id > 3），
// 让后续断言面对稳定的 3 行种子集。轮询等异步落库完成后再删。
func removeLoginHookRows(t *testing.T, ta *testkit.TestApp, token string) {
	t.Helper()
	pollLogininfor(t, ta, token, "", func(tbl *TableR[LogininforR]) bool { return tbl.Total >= 4 })
	var tbl TableR[LogininforR]
	ta.Get("/monitor/logininfor/list?pageSize=50").
		Header("Authorization", "Bearer "+token).
		Do().AssertStatus(200).Decode(&tbl)
	var ids []string
	for _, r := range tbl.Rows {
		if r.InfoID > 3 {
			ids = append(ids, strconv.FormatInt(r.InfoID, 10))
		}
	}
	if len(ids) == 0 {
		return
	}
	var resp R
	ta.Delete("/monitor/logininfor/"+strings.Join(ids, ",")).
		Header("Authorization", "Bearer "+token).
		Do().AssertStatus(200).Decode(&resp)
	if resp.Code != 200 {
		t.Fatalf("remove hook rows: code=%d msg=%s", resp.Code, resp.Msg)
	}
}

// TestLogininforListAndFilters 覆盖分页列表：种子行形状、userName/ipaddr/loginLocation LIKE、
// status 精确匹配、RuoYi 时间范围（params[beginTime]/params[endTime]）、非法范围 400、排序白名单。
func TestLogininforListAndFilters(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")
	removeLoginHookRows(t, ta, token)

	// 显式 auth policy：无 token 401
	ta.Get("/monitor/logininfor/list").Do().AssertStatus(401)

	var all TableR[LogininforR]
	ta.Get("/monitor/logininfor/list").
		Header("Authorization", "Bearer "+token).
		Do().AssertStatus(200).Decode(&all)
	if all.Code != 200 || all.Total != 3 || len(all.Rows) != 3 {
		t.Fatalf("seed list: code=%d total=%d rows=%d", all.Code, all.Total, len(all.Rows))
	}
	top := all.Rows[0]
	// 默认按 login_time DESC：种子最新是 info 3（admin 失败记录）
	if top.InfoID != 3 || top.Status != "1" || top.Msg != "密码错误" {
		t.Fatalf("default sort should put latest first: %+v", top)
	}
	if top.IPAddr == "" || top.LoginLocation == "" || top.LoginTime == 0 || top.Browser == "" || top.OS == "" {
		t.Fatalf("row shape incomplete: %+v", top)
	}

	get := func(query string) *TableR[LogininforR] {
		var tbl TableR[LogininforR]
		ta.Get("/monitor/logininfor/list"+query).
			Header("Authorization", "Bearer "+token).
			Do().AssertStatus(200).Decode(&tbl)
		return &tbl
	}
	if got := get("?userName=ad"); got.Total != 2 {
		t.Fatalf("userName LIKE 'ad' want 2 got %d", got.Total)
	}
	if got := get("?status=1"); got.Total != 1 || got.Rows[0].UserName != "admin" {
		t.Fatalf("status=1 want admin fail row, got total=%d %+v", got.Total, got.Rows)
	}
	if got := get("?ipaddr=192.168"); got.Total != 1 {
		t.Fatalf("ipaddr LIKE '192.168' want 1 got %d", got.Total)
	}
	if got := get("?loginLocation=内网"); got.Total != 3 {
		t.Fatalf("loginLocation want 3 got %d", got.Total)
	}
	// RuoYi 日期范围（URL 编码后的 params[beginTime]/params[endTime]），窗口覆盖全部种子时间
	if got := get("?params%5BbeginTime%5D=2024-12-08&params%5BendTime%5D=2024-12-11"); got.Total != 3 {
		t.Fatalf("time range want 3 got %d", got.Total)
	}
	if got := get("?params%5BbeginTime%5D=2024-12-08&params%5BendTime%5D=2024-12-09&status=0"); got.Total != 2 {
		t.Fatalf("time range + status=0 want 2 got %d", got.Total)
	}
	// 非法日期 → 400（KindInvalidArgument）
	ta.Get("/monitor/logininfor/list?params%5BbeginTime%5D=not-a-date").
		Header("Authorization", "Bearer "+token).
		Do().AssertStatus(400)
	// 排序白名单：userName 升序时首行是 admin（种子 1 与 3 同名，ry 靠后）
	if got := get("?orderByColumn=userName&isAsc=ascending"); got.Rows[0].UserName != "admin" {
		t.Fatalf("order by userName asc first row: %+v", got.Rows[0])
	}
	// 非法排序列名走白名单默认值，不报错也不注入
	if got := get("?orderByColumn=1%3D1--&isAsc=descending"); got.Total != 3 {
		t.Fatalf("order injection guard want 3 got %d", got.Total)
	}
}

// TestLogininforDeleteAndClean 覆盖批量删除（逗号分隔）、非法 ID 400、清空与显式鉴权。
func TestLogininforDeleteAndClean(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")
	removeLoginHookRows(t, ta, token)

	// 无 token → 401
	ta.Delete("/monitor/logininfor/1").Do().AssertStatus(401)
	ta.Delete("/monitor/logininfor/clean").Do().AssertStatus(401)

	del := func(ids string) {
		var resp R
		ta.Delete("/monitor/logininfor/"+ids).Header("Authorization", "Bearer "+token).
			Do().AssertStatus(200).Decode(&resp)
		if resp.Code != 200 {
			t.Fatalf("delete %s: code=%d msg=%s", ids, resp.Code, resp.Msg)
		}
	}
	del("1,2")
	if got := pollLogininfor(t, ta, token, "", func(t *TableR[LogininforR]) bool { return t.Total == 1 }); got.Total != 1 {
		t.Fatalf("after delete want 1 got %d", got.Total)
	}
	// 非法 ID 列表 → 400
	ta.Delete("/monitor/logininfor/abc").Header("Authorization", "Bearer "+token).
		Do().AssertStatus(400)
	del("clean")
	if got := pollLogininfor(t, ta, token, "", func(t *TableR[LogininforR]) bool { return t.Total == 0 }); got.Total != 0 {
		t.Fatalf("after clean want 0 got %d", got.Total)
	}
}

// TestLogininforUnlock 覆盖解锁端点：存在用户成功、不存在 404、无 token 401。
func TestLogininforUnlock(t *testing.T) {
	ta := newRuoYiApp(t)
	token := login(t, ta, "admin", "admin123")

	ta.Get("/monitor/logininfor/unlock/admin").Do().AssertStatus(401)

	var ok R
	ta.Get("/monitor/logininfor/unlock/admin").Header("Authorization", "Bearer "+token).
		Do().AssertStatus(200).Decode(&ok)
	if ok.Code != 200 {
		t.Fatalf("unlock admin: code=%d msg=%s", ok.Code, ok.Msg)
	}
	var denied R
	ta.Get("/monitor/logininfor/unlock/ghost-user").Header("Authorization", "Bearer "+token).
		Do().AssertStatus(404).Decode(&denied)
}

// TestLoginHookWritesLogininfor 覆盖登录钩子：成功登录异步写 '0'/登录成功，
// 失败登录写 '1'/用户不存在/密码错误；两条都不阻塞登录响应本身。
func TestLoginHookWritesLogininfor(t *testing.T) {
	ta := newRuoYiApp(t)

	// 成功登录（钩子异步写一条 '0'）
	token := login(t, ta, "admin", "admin123")
	success := pollLogininfor(t, ta, token, "?status=0", func(tbl *TableR[LogininforR]) bool {
		for _, r := range tbl.Rows {
			if r.UserName == "admin" && r.Msg == "登录成功" && r.InfoID > 3 {
				return true
			}
		}
		return false
	})
	found := false
	for _, r := range success.Rows {
		if r.UserName == "admin" && r.Msg == "登录成功" && r.InfoID > 3 {
			found = true
			if r.IPAddr == "" || r.LoginTime == 0 {
				t.Fatalf("hook success row incomplete: %+v", r)
			}
		}
	}
	if !found {
		t.Fatalf("hook success row missing: %+v", success.Rows)
	}

	// 失败登录：HTTP 401，同时钩子异步写一条 '1'
	var failResp map[string]any
	ta.Post("/login").JSON(map[string]string{"username": "admin", "password": "wrong-pass"}).
		Do().AssertStatus(401).Decode(&failResp)
	failed := pollLogininfor(t, ta, token, "?status=1", func(tbl *TableR[LogininforR]) bool {
		for _, r := range tbl.Rows {
			if r.Msg == "用户不存在/密码错误" {
				return true
			}
		}
		return false
	})
	_ = failed
}
