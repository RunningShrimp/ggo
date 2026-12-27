# 分层配置与热更新

`kit/config.LoadLayered[T]` 和 `Load[T]` 共用加载逻辑。下列示例将本地配置与三个远端 JSON 快照合并。后层只覆盖本层声明的字段。

```go
package app

import (
    "context"
    "log/slog"
    "sync/atomic"
    "time"

    "github.com/RunningShrimp/ggo/core/spi"
    "github.com/RunningShrimp/ggo/kit/config"
    "github.com/RunningShrimp/ggo/kit/resilience"
)

type Settings struct {
    Level slog.Level `json:"level" default:"INFO"`
    QPS   int        `json:"qps" default:"100"`
    Token string     `json:"token" secretfile:"token"`
}

func Load(common, region, service spi.ConfigSource) (*Settings, error) {
    return config.LoadLayered[Settings](
        config.WithRoot("/etc/checkout"), config.WithFile("app.json"),
        config.WithEnv("prod"), config.WithSource(common),
        config.WithSources(region, service), config.WithEnvPrefix("CHECKOUT"),
        config.WithSecretRoot("/run/secrets/checkout"),
    )
}

type quota struct{ spi.Limiter }
type LiveLimiter struct{ current atomic.Pointer[quota] }

func (l *LiveLimiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
    return l.current.Load().Allow(ctx, key)
}

// Bind 在启动阶段调用。调用前先关闭远端的主动推送，成功后再启用推送和业务流量。
func Bind(d *config.Dynamic[Settings], level *slog.LevelVar, l *LiveLimiter) (func(), error) {
    replace := func(_, next *Settings) error {
        lim, err := resilience.NewLocalLimiter(resilience.WithGlobal(float64(next.QPS), next.QPS))
        if err != nil {
            return err
        }
        l.current.Store(&quota{lim})
        return nil
    }
    initial := d.Get()
    if err := replace(nil, initial); err != nil {
        return nil, err
    }
    level.Set(initial.Level)
    removeLog := d.OnChange(func(_, next *Settings) error {
        level.Set(next.Level)
        return nil
    })
    removeLimit := d.OnChange(replace)
    return func() { removeLimit(); removeLog() }, nil
}
```

## 覆盖顺序

1. 结构体的 `default` 标签。
2. `/etc/checkout/app.json`，可用 `WithAllowMissingFile()` 允许缺失。
3. 存在时读取 `/etc/checkout/app.prod.json`。
4. `common`、`region`、`service`，顺序来自 `WithSource` 和 `WithSources`。当前加载器只接受 JSON 或未标记格式的 JSON。
5. 环境变量，如 `CHECKOUT_LEVEL`。
6. `/run/secrets/checkout/token` 覆盖 `CHECKOUT_TOKEN`，然后执行结构体的 `Validate()` 与 `WithValidator`。

显式指定 `WithRoot` 后，两个配置文件都使用该目录下的相对路径。密钥必须提供独立的 `WithSecretRoot`，单个文件上限为 64 KiB。两处都通过 `os.OpenRoot` 拒绝越界路径与符号链接。

## 热更新与补偿

`config.Watch[Settings](ctx, src, onErr, opts...)` 订阅一个提供完整 JSON 快照的动态源，每次将该快照放在本地文件和环境变量之间。静态多源读取可直接调用上例的 `Load`。多源动态场景可让 Koanf 在上游合并后发布完整快照。数字版本按顺序递增，Koanf 与挂载卷的 SHA-256 内容摘要按是否变化判重。

在应用装配处将同一个 `level` 传入 `obs.WithLevelVar`，将 `l` 传入 `defaults.WithLimiter`。退出时调用 `Bind` 返回的注销函数并取消监听上下文。调整日志与限流都发生在应用层，`kit/config` 只管理快照。

回调必须把两个参数视为只读，先校验，再产生副作用。成功后才把新版本和快照提交给 `Get()`。如果限流校验失败，先前成功的日志回调会收到对调的参数并恢复原级别。限流器重建时令牌桶也会重置。回调返回错误或 panic 后，框架逆序补偿已成功的回调，补偿失败仍继续其余补偿，最后将合并错误交给 `onErr`。失败的版本可以重试。

补偿期间其他 goroutine 可能短暂观察到新的日志级别。需要跨字段一致视图的读者应一次读取 `Get()`，用同一快照完成本次操作。
