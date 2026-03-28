package tests

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	aws "github.com/aws/aws-sdk-go-v2/aws"
	lambdasdk "github.com/aws/aws-sdk-go-v2/service/lambda"
)

func TestSAMBackedInvocation(t *testing.T) {
	if _, err := exec.LookPath("sam"); err != nil {
		t.Skip("sam CLI not available")
	}
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("docker not available")
	}

	projectDir := t.TempDir()
	templatePath := filepath.Join(projectDir, "template.yaml")
	appPath := filepath.Join(projectDir, "app.py")
	if err := os.WriteFile(appPath, []byte(`
def handler(event, context):
    return {"message": "hello from sam", "event": event}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(templatePath, []byte(`
AWSTemplateFormatVersion: '2010-09-09'
Transform: AWS::Serverless-2016-10-31
Resources:
  DemoFunction:
    Type: AWS::Serverless::Function
    Properties:
      FunctionName: demo
      Runtime: python3.11
      Handler: app.handler
      CodeUri: .
      Timeout: 3
`), 0o644); err != nil {
		t.Fatal(err)
	}

	buildCmd := exec.Command("sam", "build", "-t", templatePath)
	buildCmd.Dir = projectDir
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Skipf("sam build failed: %v: %s", err, out)
	}

	samPort := reservePort(t)
	samCmd := exec.Command("sam", "local", "start-lambda", "-t", filepath.Join(projectDir, ".aws-sam", "build", "template.yaml"), "--host", "127.0.0.1", "-p", strconv.Itoa(samPort))
	samCmd.Dir = projectDir
	samLog, err := os.Create(filepath.Join(projectDir, "sam.log"))
	if err != nil {
		t.Fatal(err)
	}
	samCmd.Stdout = samLog
	samCmd.Stderr = samLog
	if err := samCmd.Start(); err != nil {
		t.Skipf("sam local start-lambda failed to start: %v", err)
	}
	defer func() {
		if samCmd.Process != nil {
			_ = samCmd.Process.Kill()
			_, _ = samCmd.Process.Wait()
		}
		_ = samLog.Close()
	}()
	waitForHTTPReady(t, fmt.Sprintf("http://127.0.0.1:%d/2015-03-31/functions/", samPort))

	sqsBaseURL, _ := startSQSProcess(t)
	lambdaBaseURL, _ := startLambdaProcessWithTemplate(t, fmt.Sprintf("http://127.0.0.1:%d", samPort), filepath.Join(projectDir, ".aws-sam", "build", "template.yaml"), filepath.Join(projectDir, "lambda.db"), sqsBaseURL)
	client := newLambdaClient(t, lambdaBaseURL)

	waitFor(t, 20*time.Second, func() bool {
		out, err := client.ListFunctions(context.Background(), &lambdasdk.ListFunctionsInput{})
		return err == nil && len(out.Functions) >= 1
	})
	invokeOut, err := client.Invoke(context.Background(), &lambdasdk.InvokeInput{
		FunctionName: aws.String("demo"),
		Payload:      []byte(`{"from":"test"}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(invokeOut.Payload), "hello from sam") {
		t.Fatalf("unexpected invoke payload: %s", invokeOut.Payload)
	}
}
