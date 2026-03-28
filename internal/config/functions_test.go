package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDiscoveredFunctions(t *testing.T) {
	dir := t.TempDir()
	templatePath := filepath.Join(dir, "template.yaml")
	if err := os.WriteFile(templatePath, []byte(`
Resources:
  TemplateNamed:
    Type: AWS::Serverless::Function
    Properties:
      FunctionName: named
      Runtime: python3.12
      Handler: app.handler
  TemplateImplicit:
    Type: AWS::Serverless::Function
    Properties:
      Runtime: go1.x
      Handler: bootstrap
`), 0o644); err != nil {
		t.Fatal(err)
	}
	staticPath := filepath.Join(dir, "functions.yaml")
	if err := os.WriteFile(staticPath, []byte(`
functions:
  - functionName: static-demo
    logicalId: StaticDemo
    backendTarget: StaticDemo
`), 0o644); err != nil {
		t.Fatal(err)
	}

	functions, err := LoadDiscoveredFunctions(Config{
		Region:           "us-east-1",
		AccountID:        "000000000000",
		SAMTemplatePath:  templatePath,
		StaticConfigPath: staticPath,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(functions) != 3 {
		t.Fatalf("expected 3 discovered functions, got %d", len(functions))
	}
	if functions[0].SourceKind == "" {
		t.Fatal("expected discovered functions to carry source metadata")
	}
}
