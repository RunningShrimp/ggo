package config

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// parseTree 按扩展名解析配置文件为 map[string]any 树。
func parseTree(path string, data []byte) (map[string]any, error) {
	switch {
	case strings.HasSuffix(path, ".json"):
		var tree map[string]any
		if err := json.Unmarshal(data, &tree); err != nil {
			return nil, fmt.Errorf("config: parse %s: %w", path, err)
		}
		return tree, nil
	case strings.HasSuffix(path, ".yaml"), strings.HasSuffix(path, ".yml"):
		tree, err := parseYAML(string(data))
		if err != nil {
			return nil, fmt.Errorf("config: parse %s: %w", path, err)
		}
		return tree, nil
	default:
		return nil, fmt.Errorf("config: unsupported config format %s", path)
	}
}

// parseYAML 解析受限 YAML 子集：缩进嵌套映射、标量值（字符串/数字/布尔）、
// 标量列表（- item）、行内 # 注释。不支持锚点、多文档、流式语法。
// 容器类型（map/list）由首个子行懒决定。
func parseYAML(src string) (map[string]any, error) {
	root := map[string]any{}
	type frame struct {
		indent int
		// 已定型容器（二选一非 nil）
		m    map[string]any
		list *[]any
		// 未定型：挂在 parent 的 key 下，首个子行决定 map 或 list
		parent map[string]any
		key    string
	}
	stack := []frame{{indent: -1, m: root}}
	current := func() *frame { return &stack[len(stack)-1] }

	for i, raw := range lines(src) {
		text := stripComment(raw)
		if strings.TrimSpace(text) == "" {
			continue
		}
		indent := countIndent(text)
		trimmed := strings.TrimSpace(text)

		for len(stack) > 1 && indent <= stack[len(stack)-1].indent {
			stack = stack[:len(stack)-1]
		}
		f := current()

		// 未定型 frame：首个子行定型
		if f.m == nil && f.list == nil {
			if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
				lst := &[]any{}
				f.parent[f.key] = lst
				f.list = lst
			} else {
				m := map[string]any{}
				f.parent[f.key] = m
				f.m = m
			}
		}

		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			if f.list == nil {
				return nil, fmt.Errorf("line %d: list item under scalar", i+1)
			}
			*f.list = append(*f.list, parseScalar(strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))))
			continue
		}
		if f.m == nil {
			return nil, fmt.Errorf("line %d: mapping key under list", i+1)
		}
		key, val, ok := strings.Cut(trimmed, ":")
		if !ok {
			return nil, fmt.Errorf("line %d: expected key: value", i+1)
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return nil, fmt.Errorf("line %d: empty key", i+1)
		}
		if val == "" {
			stack = append(stack, frame{indent: indent, parent: f.m, key: key})
			continue
		}
		f.m[key] = parseScalar(val)
	}
	return root, nil
}

func lines(src string) []string {
	return strings.Split(src, "\n")
}

func countIndent(text string) int {
	n := 0
	for _, c := range text {
		if c == ' ' {
			n++
			continue
		}
		break
	}
	return n
}

// stripComment 去掉行内注释（不在引号内的 # 之后内容）。
func stripComment(line string) string {
	inSingle, inDouble := false, false
	for i, c := range line {
		switch c {
		case '\'':
			if !inDouble {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle {
				inDouble = !inDouble
			}
		case '#':
			if !inSingle && !inDouble && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t') {
				return line[:i]
			}
		}
	}
	return line
}

// parseScalar 解析 YAML 标量（去引号、true/false、数字）。
func parseScalar(s string) any {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && (s[0] == '"' && s[len(s)-1] == '"' || s[0] == '\'' && s[len(s)-1] == '\'') {
		return s[1 : len(s)-1]
	}
	switch s {
	case "true":
		return true
	case "false":
		return false
	case "null", "~":
		return ""
	}
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		return float64(n)
	}
	if f, err := strconv.ParseFloat(s, 64); err == nil {
		return f
	}
	return s
}
