package main

import "fmt"

// demoJWTSecret 是内置演示密钥。只能在显式 --demo 模式下使用（D-SEC-02，
// 2026-12-14 裁决：生产口径 fail-closed，演示口径显式开关）。
const demoJWTSecret = "ruoyi-demo-secret-change-me-32b!"

// resolveJWTSecret 落实 JWT 密钥准入策略（D-SEC-02，fail-closed）：
// 显式提供的密钥（--jwt-secret / RUOYI_JWT_SECRET）必须 >=32 字节（RFC 7518 §3.2），过短一律报错
// （即使处于演示模式）；未提供密钥时，仅当 demo=true 才回退内置演示密钥，否则拒绝启动。
func resolveJWTSecret(provided string, demo bool) (string, error) {
	if provided != "" {
		if len(provided) < 32 {
			return "", fmt.Errorf(
				"ruoyi: jwt secret too short: got %d bytes, need >= 32 (set --jwt-secret or RUOYI_JWT_SECRET)",
				len(provided),
			)
		}
		return provided, nil
	}
	if demo {
		return demoJWTSecret, nil
	}
	return "", fmt.Errorf(
		"ruoyi: jwt secret is required: set --jwt-secret or RUOYI_JWT_SECRET (>= 32 bytes), " +
			"or pass --demo for the built-in demo secret",
	)
}
