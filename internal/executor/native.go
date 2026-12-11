package executor

// NativeExecutor:Lite 路径的动作执行器 —— 用 Go 直接处理快照文件,
// 与 Full 路径(Docker)保持同一 argv 契约与同一输出格式。零进程派生、零网络。

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
)

type NativeExecutor struct{}

func (n NativeExecutor) Run(ctx context.Context, argv []string) (string, error) {
	if len(argv) == 0 {
		return "", fmt.Errorf("native executor: empty argv")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	var (
		out string
		err error
	)
	switch argv[0] {
	case "grep":
		out, err = n.grep(ctx, argv)
	case "tail":
		out, err = n.tail(ctx, argv)
	case "wc":
		out, err = n.wc(ctx, argv)
	case "ls":
		out, err = n.ls(ctx, argv)
	default:
		// 未进白名单构建器的命令不可能到达;到达即视为政策违约
		return "", fmt.Errorf("native executor: unsupported command %q (policy violation)", argv[0])
	}
	if err != nil {
		return "", err
	}
	return Truncate(out, 64<<10), nil // 输出有界(改进计划任务3)
}

// grep [-inE|-iE|-c] pattern [--] path
func (n NativeExecutor) grep(ctx context.Context, argv []string) (string, error) {
	lineNo, insensitive, extended, count := false, false, false, false
	var pattern, path string
	args := argv[1:]
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-inE":
			lineNo, insensitive, extended = true, true, true
		case a == "-iE":
			insensitive, extended = true, true
		case a == "-c":
			count = true
		case a == "--":
			if i+1 < len(args) {
				path = args[i+1]
			}
			i = len(args)
		case strings.HasPrefix(a, "-"):
			return "", fmt.Errorf("native grep: unsupported flag %q", a)
		default:
			if pattern == "" {
				pattern = a
			} else if path == "" {
				path = a
			}
		}
	}
	if pattern == "" || path == "" {
		return "", fmt.Errorf("native grep: need pattern and path")
	}
	expr := pattern
	if !extended {
		expr = regexp.QuoteMeta(pattern)
	}
	if insensitive {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return "", fmt.Errorf("native grep: bad pattern: %v", err)
	}
	lines, err := readAllLines(ctx, path)
	if err != nil {
		return "", err
	}
	var out []string
	matched := 0
	for i, line := range lines {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if re.MatchString(line) {
			matched++
			if lineNo {
				out = append(out, fmt.Sprintf("%d:%s", i+1, line))
			} else {
				out = append(out, line)
			}
		}
	}
	if count {
		return fmt.Sprintf("%d", matched), nil
	}
	return strings.Join(out, "\n"), nil
}

// tail -n N path
func (n NativeExecutor) tail(ctx context.Context, argv []string) (string, error) {
	var nLines int
	var path string
	args := argv[1:]
	for i := 0; i < len(args); i++ {
		switch args[i] {
		case "-n":
			if i+1 >= len(args) {
				return "", fmt.Errorf("native tail: -n needs a number")
			}
			if _, err := fmt.Sscanf(args[i+1], "%d", &nLines); err != nil {
				return "", fmt.Errorf("native tail: bad -n %q", args[i+1])
			}
			i++
		default:
			path = args[i]
		}
	}
	if path == "" {
		return "", fmt.Errorf("native tail: need path")
	}
	lines, err := readAllLines(ctx, path)
	if err != nil {
		return "", err
	}
	if nLines <= 0 || nLines > len(lines) {
		nLines = len(lines)
	}
	return strings.Join(lines[len(lines)-nLines:], "\n"), nil
}

// wc -l path
func (n NativeExecutor) wc(ctx context.Context, argv []string) (string, error) {
	var path string
	for _, a := range argv[1:] {
		if a == "-l" {
			continue
		}
		path = a
	}
	if path == "" {
		return "", fmt.Errorf("native wc: need path")
	}
	lines, err := readAllLines(ctx, path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%d %s", len(lines), path), nil
}

// ls -la path(仅本任务快照目录;时间戳固定避免噪音)
func (n NativeExecutor) ls(ctx context.Context, argv []string) (string, error) {
	var path string
	for _, a := range argv[1:] {
		if a == "-la" || a == "-1" {
			continue
		}
		path = a
	}
	if path == "" {
		return "", fmt.Errorf("native ls: need path")
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", fmt.Errorf("native ls: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return strings.Join(names, "\n"), nil
}

func readAllLines(ctx context.Context, path string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("native exec: %v", err)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s := strings.ReplaceAll(string(b), "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil, nil
	}
	return strings.Split(s, "\n"), nil
}
