package model

import (
	"fmt"
	"strings"
)

func FunctionARN(region, accountID, functionName string) string {
	return fmt.Sprintf("arn:aws:lambda:%s:%s:function:%s", region, accountID, functionName)
}

func EventSourceMappingARN(region, accountID, uuid string) string {
	return fmt.Sprintf("arn:aws:lambda:%s:%s:event-source-mapping:%s", region, accountID, uuid)
}

func QueueNameFromARN(arn string) (string, bool) {
	parts := strings.Split(arn, ":")
	if len(parts) < 6 {
		return "", false
	}
	resource := parts[5]
	if resource == "" {
		return "", false
	}
	return resource, true
}
