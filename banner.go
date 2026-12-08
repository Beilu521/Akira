package main

// banner.go — 启动横幅（Gemini CLI 风格）：ANSI 渐变色 ASCII Logo。
// 约束：零第三方依赖；输出走 stderr，保证 stdout 上的 JSON 报告可安全重定向；
// 管道 / 重定向 / NO_COLOR / 旧终端自动降级为纯文本。

import (
	"fmt"
	"os"
	"strconv"
)

const version = "0.1.0"

var bannerLines = []string{
	" █████╗  ██╗  ██╗ ██╗ ██████╗  █████╗ ",
	"██╔══██╗ ██║ ██╔╝ ██║ ██╔══██╗ ██╔══██╗",
	"███████║ █████╔╝  ██║ ██████╔╝  ███████║",
	"██╔══██║ ██╔═██╗  ██║ ██╔══██╗ ██╔══██║",
	"██║  ██║ ██║  ██╗ ██║ ██║  ██║ ██║  ██║",
	"╚═╝  ╚═╝ ╚═╝  ╚═╝ ╚═╝ ╚═╝  ╚═╝ ╚═╝  ╚═╝",
}

var tagline = "AKIRA · 运维取证 Agent v" + version + " — 告警进 → 沙箱取证 → 结构化诊断报告"

// 渐变端点 RGB：金黄 → 深橙（火焰色）。
var (
	gradFrom = [3]int{0xFF, 0xC5, 0x3D}
	gradTo   = [3]int{0xFF, 0x4E, 0x11}
)

// printBanner 向 stderr 打印横幅（stderr 不参与 JSON 重定向）。
func printBanner() {
	enableVT()
	colored := colorEnabled()
	for _, line := range renderBanner(colored) {
		fmt.Fprintln(os.Stderr, line)
	}
}

// renderBanner 生成横幅各行，colored 控制是否着色（纯函数便于测试）。
func renderBanner(colored bool) []string {
	out := make([]string, 0, len(bannerLines)+2)
	for i, line := range bannerLines {
		if colored {
			t := float64(i) / float64(len(bannerLines)-1)
			line = truecolor(line,
				lerp(gradFrom[0], gradTo[0], t),
				lerp(gradFrom[1], gradTo[1], t),
				lerp(gradFrom[2], gradTo[2], t))
		}
		out = append(out, line)
	}
	if colored {
		out = append(out, "", "\x1b[90m"+tagline+"\x1b[0m", "")
	} else {
		out = append(out, "", tagline, "")
	}
	return out
}

// colorEnabled 判断当前环境能否安全输出 ANSI 颜色：
// 显式禁用（NO_COLOR / dumb 终端）或 stderr 被重定向时返回 false。
func colorEnabled() bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	fi, err := os.Stderr.Stat()
	if err != nil || fi.Mode()&os.ModeCharDevice == 0 {
		return false
	}
	return true
}

func lerp(a, b int, t float64) int { return a + int(float64(b-a)*t) }

func truecolor(s string, r, g, b int) string {
	return "\x1b[38;2;" + strconv.Itoa(r) + ";" + strconv.Itoa(g) + ";" + strconv.Itoa(b) + "m" + s + "\x1b[0m"
}
