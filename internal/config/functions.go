package config

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"

	"emulator-aws-lambda/internal/model"
)

type StaticFile struct {
	Functions []StaticFunction `yaml:"functions" json:"functions"`
}

type StaticFunction struct {
	FunctionName  string `yaml:"functionName" json:"functionName"`
	LogicalID     string `yaml:"logicalId" json:"logicalId"`
	BackendTarget string `yaml:"backendTarget" json:"backendTarget"`
	Runtime       string `yaml:"runtime" json:"runtime"`
	Handler       string `yaml:"handler" json:"handler"`
	Role          string `yaml:"role" json:"role"`
	Description   string `yaml:"description" json:"description"`
	PackageType   string `yaml:"packageType" json:"packageType"`
	Timeout       int32  `yaml:"timeout" json:"timeout"`
	MemorySize    int32  `yaml:"memorySize" json:"memorySize"`
}

type templateFile struct {
	Resources map[string]templateResource `yaml:"Resources"`
}

type templateResource struct {
	Type       string         `yaml:"Type"`
	Properties map[string]any `yaml:"Properties"`
}

func LoadDiscoveredFunctions(cfg Config) ([]model.Function, error) {
	var out []model.Function

	if cfg.SAMTemplatePath != "" {
		functions, err := loadFunctionsFromTemplate(cfg)
		if err != nil {
			return nil, err
		}
		out = append(out, functions...)
	}
	if cfg.StaticConfigPath != "" {
		functions, err := loadFunctionsFromStaticConfig(cfg)
		if err != nil {
			return nil, err
		}
		out = append(out, functions...)
	}
	return out, nil
}

func loadFunctionsFromTemplate(cfg Config) ([]model.Function, error) {
	raw, err := os.ReadFile(cfg.SAMTemplatePath)
	if err != nil {
		return nil, err
	}

	var doc templateFile
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}

	now := time.Now().UTC()
	out := make([]model.Function, 0, len(doc.Resources))
	for logicalID, resource := range doc.Resources {
		if resource.Type != "AWS::Serverless::Function" && resource.Type != "AWS::Lambda::Function" {
			continue
		}
		functionName := stringProp(resource.Properties, "FunctionName")
		if functionName == "" {
			functionName = logicalID
		}
		backendTarget := logicalID
		out = append(out, model.Function{
			FunctionName:  functionName,
			FunctionArn:   model.FunctionARN(cfg.Region, cfg.AccountID, functionName),
			LogicalID:     logicalID,
			BackendType:   "sam",
			BackendTarget: backendTarget,
			Runtime:       stringProp(resource.Properties, "Runtime"),
			Handler:       stringProp(resource.Properties, "Handler"),
			Role:          stringProp(resource.Properties, "Role"),
			Description:   stringProp(resource.Properties, "Description"),
			PackageType:   fallback(stringProp(resource.Properties, "PackageType"), "Zip"),
			Timeout:       int32Prop(resource.Properties, "Timeout", 3),
			MemorySize:    int32Prop(resource.Properties, "MemorySize", 128),
			SourceKind:    "sam-template",
			SourcePath:    absOrSelf(cfg.SAMTemplatePath),
			LastModified:  now,
			CreatedAt:     now,
			UpdatedAt:     now,
		})
	}
	return out, nil
}

func loadFunctionsFromStaticConfig(cfg Config) ([]model.Function, error) {
	raw, err := os.ReadFile(cfg.StaticConfigPath)
	if err != nil {
		return nil, err
	}
	var doc StaticFile
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	out := make([]model.Function, 0, len(doc.Functions))
	for _, item := range doc.Functions {
		if item.FunctionName == "" {
			return nil, fmt.Errorf("static function config requires functionName")
		}
		backendTarget := item.BackendTarget
		if backendTarget == "" {
			backendTarget = fallback(item.LogicalID, item.FunctionName)
		}
		out = append(out, model.Function{
			FunctionName:  item.FunctionName,
			FunctionArn:   model.FunctionARN(cfg.Region, cfg.AccountID, item.FunctionName),
			LogicalID:     item.LogicalID,
			BackendType:   "sam",
			BackendTarget: backendTarget,
			Runtime:       item.Runtime,
			Handler:       item.Handler,
			Role:          item.Role,
			Description:   item.Description,
			PackageType:   fallback(item.PackageType, "Zip"),
			Timeout:       int32Or(item.Timeout, 3),
			MemorySize:    int32Or(item.MemorySize, 128),
			SourceKind:    "static-config",
			SourcePath:    absOrSelf(cfg.StaticConfigPath),
			LastModified:  now,
			CreatedAt:     now,
			UpdatedAt:     now,
		})
	}
	return out, nil
}

func stringProp(properties map[string]any, key string) string {
	value, ok := properties[key]
	if !ok {
		return ""
	}
	switch typed := value.(type) {
	case string:
		return typed
	default:
		return ""
	}
}

func int32Prop(properties map[string]any, key string, fallbackValue int32) int32 {
	value, ok := properties[key]
	if !ok {
		return fallbackValue
	}
	switch typed := value.(type) {
	case int:
		return int32(typed)
	case int64:
		return int32(typed)
	case float64:
		return int32(typed)
	default:
		return fallbackValue
	}
}

func fallback(value, fallbackValue string) string {
	if value == "" {
		return fallbackValue
	}
	return value
}

func int32Or(value, fallbackValue int32) int32 {
	if value == 0 {
		return fallbackValue
	}
	return value
}

func absOrSelf(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		return path
	}
	return abs
}
