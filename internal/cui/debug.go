// debug.go：渲染管线调试日志。默认由前端注入文件输出
// （%TEMP%\ag-cui-debug.log），记录消息流、组件操作与重绘行数，
// 用于排查"无输出/闪烁/错位"类问题。未注入时全部为空操作。
package cui

import (
	"fmt"
	"io"
	"sync"
	"time"
)

var (
	debugMu  sync.Mutex
	debugOut io.Writer
)

// SetDebugLogger 注入调试日志输出；nil 关闭。
func SetDebugLogger(w io.Writer) {
	debugMu.Lock()
	debugOut = w
	debugMu.Unlock()
}

// Debugf 输出一条带毫秒时间戳的调试日志（未启用时为空操作）。
func Debugf(format string, args ...any) {
	debugMu.Lock()
	defer debugMu.Unlock()
	if debugOut == nil {
		return
	}
	fmt.Fprintf(debugOut, "%s [cui] %s\n", time.Now().Format("15:04:05.000"), fmt.Sprintf(format, args...))
}
