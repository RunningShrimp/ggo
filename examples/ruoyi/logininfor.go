package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
	"github.com/RunningShrimp/ggo/kit/jobs"
)

// ---- 登录日志（sys_logininfor）：RuoYi 登录轨迹的查询/删除/清空/解锁 ----

// LoginLogR 是一条登录轨迹（异步队列载荷，同构 sys_logininfor 行）。
type LoginLogR struct {
	UserName      string
	IPAddr        string
	LoginLocation string
	Browser       string
	OS            string
	Status        string // '0' 成功 '1' 失败（对齐 RuoYi char(1)，前端 sys_common_status 字典直接消费）
	Msg           string
	LoginTime     int64
}

// LoginLogEnqueuer 由 main 注入（kit/jobs Worker 或同步实现）；解耦 auth 与落库细节。
type LoginLogEnqueuer interface {
	EnqueueLoginLog(ctx context.Context, e LoginLogR)
}

// loginLogQueue 基于 kit/jobs Pool 的异步登录日志队列（背压有界，停机排空）。
type loginLogQueue struct {
	pool *jobs.Pool
	db   *sql.DB
}

// newLoginLogQueue 构造 Pool 并注册落库 handler。
func newLoginLogQueue(db *sql.DB) (*loginLogQueue, error) {
	p, err := jobs.NewPool(jobs.WithName("jobs.logininfor"), jobs.WithConcurrency(2), jobs.WithQueueSize(256))
	if err != nil {
		return nil, err
	}
	q := &loginLogQueue{pool: p, db: db}
	if err := p.Register("logininfor", q.writeOne); err != nil {
		return nil, err
	}
	return q, nil
}

// EnqueueLoginLog 投递一条登录日志（写入失败不影响登录主链路）。
func (q *loginLogQueue) EnqueueLoginLog(ctx context.Context, e LoginLogR) {
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	_ = q.pool.Enqueue(ctx, jobs.Job{Type: "logininfor", Payload: raw})
}

// writeOne 单条落库（参数化写入；失败返回给队列记录/处理）。
func (q *loginLogQueue) writeOne(ctx context.Context, job jobs.Job) error {
	var e LoginLogR
	if err := json.Unmarshal(job.Payload, &e); err != nil {
		return fmt.Errorf("ruoyi: decode logininfor job: %w", err)
	}
	_, err := q.db.ExecContext(ctx,
		`INSERT INTO sys_logininfor (user_name, ipaddr, login_location, browser, os, status, msg, login_time)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		e.UserName, e.IPAddr, e.LoginLocation, e.Browser, e.OS, e.Status, e.Msg, e.LoginTime)
	return err
}

// uaInfo 从 User-Agent 粗解浏览器与操作系统（无三方依赖的最小复刻，仅服务日志展示）。
func uaInfo(ua string) (browser, os string) {
	switch {
	case strings.Contains(ua, "Edg/"):
		browser = "Edge"
	case strings.Contains(ua, "OPR/"):
		browser = "Opera"
	case strings.Contains(ua, "Chrome/"):
		browser = "Chrome"
	case strings.Contains(ua, "Firefox/"):
		browser = "Firefox"
	case strings.Contains(ua, "Safari/"):
		browser = "Safari"
	default:
		browser = "Unknown"
	}
	switch {
	case strings.Contains(ua, "Windows NT"):
		os = "Windows"
	case strings.Contains(ua, "Android"):
		os = "Android"
	case strings.Contains(ua, "iPhone"), strings.Contains(ua, "iPad"):
		os = "iOS"
	case strings.Contains(ua, "Mac OS X"):
		os = "macOS"
	case strings.Contains(ua, "Linux"):
		os = "Linux"
	default:
		os = "Unknown"
	}
	return browser, os
}

// loginLocation 复刻 RuoYi 内网/外网地点语义（无 geo 库：内网标记，其余未知）。
func loginLocation(ip string) string {
	if ip == "" {
		return "内网"
	}
	addr, err := netip.ParseAddr(strings.Trim(ip, "[]"))
	if err != nil {
		return "未知"
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsLinkLocalUnicast() {
		return "内网"
	}
	return "未知"
}

// LogininforR 是 sys_logininfor 的 API 视图（字段名对齐 RuoYi 前端）。
type LogininforR struct {
	InfoID        int64  `json:"infoId"`
	UserName      string `json:"userName"`
	IPAddr        string `json:"ipaddr"`
	LoginLocation string `json:"loginLocation"`
	Browser       string `json:"browser"`
	OS            string `json:"os"`
	Status        string `json:"status"`
	Msg           string `json:"msg"`
	LoginTime     int64  `json:"loginTime"`
}

// LogininforListReq 查询参数：分页 + 筛选 + RuoYi 日期范围（params[beginTime]/params[endTime]）+ 排序。
type LogininforListReq struct {
	PageReq
	UserName   string `json:"-" query:"userName"`
	IPAddr     string `json:"-" query:"ipaddr"`
	Status     string `json:"-" query:"status"`
	Location   string `json:"-" query:"loginLocation"`
	BeginTime  string `json:"-" query:"params[beginTime]"`
	EndTime    string `json:"-" query:"params[endTime]"`
	OrderByCol string `json:"-" query:"orderByColumn"`
	IsAsc      string `json:"-" query:"isAsc"`
}

// timeRange 把 RuoYi 的 'yyyy-MM-dd' 日期串折叠为闭区间秒级时间范围（end 含当天全天）。
func timeRange(begin, end string) (int64, int64, bool) {
	day := func(s string, plusDay bool) (int64, bool) {
		t, err := time.ParseInLocation("2006-01-02", s, time.Local)
		if err != nil {
			return 0, false
		}
		if plusDay {
			t = t.AddDate(0, 0, 1)
		}
		return t.Unix(), true
	}
	lo, lb := int64(0), true
	if begin != "" {
		lo, lb = day(begin, false)
	}
	hi, hb := int64(0), true
	if end != "" {
		hi, hb = day(end, true)
	}
	return lo, hi, lb && hb
}

// logininforOrder 把前端 orderByColumn 折叠为白名单 SQL 列（默认登录时间倒序，杜绝注入面）。
func logininforOrder(col, isAsc string) string {
	name := "login_time"
	switch col {
	case "userName":
		name = "user_name"
	case "ipaddr":
		name = "ipaddr"
	case "loginTime":
		name = "login_time"
	}
	dir := "DESC"
	if isAsc == "ascending" {
		dir = "ASC"
	}
	return " ORDER BY " + name + " " + dir
}

// listLogininfors 端点：分页列表（筛选 userName/ipaddr/status/loginLocation/时间范围 + 排序）。
func (s *Store) listLogininfors(ctx context.Context, req LogininforListReq) (TableR[LogininforR], error) {
	args := []any{}
	where := " WHERE 1=1" +
		clause("user_name", req.UserName, &args) +
		clause("ipaddr", req.IPAddr, &args) +
		clause("login_location", req.Location, &args) +
		clauseEq("status", req.Status, &args)
	if req.BeginTime != "" || req.EndTime != "" {
		lo, hi, ok := timeRange(req.BeginTime, req.EndTime)
		if !ok {
			return TableR[LogininforR]{}, contract.NewError(contract.KindInvalidArgument, "", "时间范围格式应为 yyyy-MM-dd")
		}
		if req.BeginTime != "" {
			where += " AND login_time >= ?"
			args = append(args, lo)
		}
		if req.EndTime != "" {
			where += " AND login_time < ?"
			args = append(args, hi)
		}
	}
	var total int64
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(1) FROM sys_logininfor"+where, args...).Scan(&total); err != nil {
		return TableR[LogininforR]{}, fmt.Errorf("ruoyi: count logininfors: %w", err)
	}
	args = append(args, req.PageSize, req.offset())
	rows, err := s.db.QueryContext(ctx,
		`SELECT info_id, user_name, ipaddr, login_location, browser, os, status, msg, login_time
		 FROM sys_logininfor`+where+logininforOrder(req.OrderByCol, req.IsAsc)+` LIMIT ? OFFSET ?`, args...)
	if err != nil {
		return TableR[LogininforR]{}, fmt.Errorf("ruoyi: list logininfors: %w", err)
	}
	defer rows.Close()
	list := []LogininforR{}
	for rows.Next() {
		var l LogininforR
		if err := rows.Scan(
			&l.InfoID, &l.UserName, &l.IPAddr, &l.LoginLocation,
			&l.Browser, &l.OS, &l.Status, &l.Msg, &l.LoginTime,
		); err != nil {
			return TableR[LogininforR]{}, fmt.Errorf("ruoyi: scan logininfor: %w", err)
		}
		list = append(list, l)
	}
	return *tableR(total, rowsOrEmpty(list)), rows.Err()
}

// LogininforDelReq 逗号分隔的 infoId 列表（与若依一致：DELETE /monitor/logininfor/{infoIds} 传 "1,2,3"）。
type LogininforDelReq struct {
	InfoIDs string `path:"infoIds" validate:"required"`
}

// delLogininfors 端点：按逗号分隔 infoId 批量物理删除。
func (s *Store) delLogininfors(ctx context.Context, req LogininforDelReq) (R, error) {
	ids, err := parseIntList(req.InfoIDs)
	if err != nil {
		return R{}, contract.NewError(contract.KindInvalidArgument, "", "删除登录日志参数错误，ID 列表格式应为 '1,2,3'")
	}
	if err := s.tx.WithinTx(ctx, func(txCtx context.Context) error {
		exec := sqltx.Executor(txCtx, s.db)
		for _, id := range ids {
			if _, err := exec.ExecContext(txCtx, `DELETE FROM sys_logininfor WHERE info_id = ?`, id); err != nil {
				return fmt.Errorf("ruoyi: delete logininfor: %w", err)
			}
		}
		return nil
	}); err != nil {
		return R{}, err
	}
	return *rc(), nil
}

// cleanLogininfors 端点：清空全部登录日志。
func (s *Store) cleanLogininfors(ctx context.Context, _ httpx.Empty) (R, error) {
	if _, err := s.db.ExecContext(ctx, `DELETE FROM sys_logininfor`); err != nil {
		return R{}, fmt.Errorf("ruoyi: clean logininfors: %w", err)
	}
	return *rc(), nil
}

// UnlockReq 解锁目标用户名（RuoYi 前端为 GET /monitor/logininfor/unlock/{userName}）。
type UnlockReq struct {
	UserName string `path:"userName" validate:"required"`
}

// unlockLogininfor 端点：校验用户存在后返回成功（本实现无 Redis 重试锁缓存，
// 解锁语义等价于「确认该账号未被误锁」，不删日志、不改用户状态）。
func (s *Store) unlockLogininfor(ctx context.Context, req UnlockReq) (R, error) {
	var n int64
	if err := s.db.QueryRowContext(ctx,
		`SELECT COUNT(1) FROM sys_user WHERE user_name = ? AND del_flag = '0'`, req.UserName).Scan(&n); err != nil {
		return R{}, fmt.Errorf("ruoyi: unlock check: %w", err)
	}
	if n == 0 {
		return R{}, errUserNotFound
	}
	return *rc(), nil
}
