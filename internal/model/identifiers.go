package model

import "strings"

func ParseFunctionIdentifier(raw string) (name string, qualifier string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", ""
	}
	switch {
	case strings.HasPrefix(value, "arn:") && strings.Contains(value, ":function:"):
		value = value[strings.Index(value, ":function:")+len(":function:"):]
	case strings.Contains(value, ":function:"):
		value = value[strings.Index(value, ":function:")+len(":function:"):]
	case strings.HasPrefix(value, "function:"):
		value = strings.TrimPrefix(value, "function:")
	}
	parts := strings.SplitN(value, ":", 2)
	name = parts[0]
	if len(parts) == 2 {
		qualifier = parts[1]
	}
	return name, qualifier
}
