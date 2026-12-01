package runtimeassets

import (
	"runtime"
	"time"
)

// ValidationTimeout 返回完整资源校验的单次时间预算，资源锁与应用启动共用。
// Windows 首次安装后需要读取大量冷文件，使用独立预算覆盖该 I/O；
// 调用方仍须从自己的上下文派生超时，并在校验结束时释放定时器。
func ValidationTimeout() time.Duration {
	if runtime.GOOS == "windows" {
		return 2 * time.Minute
	}
	return 30 * time.Second
}
