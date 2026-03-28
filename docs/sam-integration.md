# SAM integration

## Model

`lambdad` is not a runtime executor. SAM runs the function code. `lambdad` owns function discovery, invoke routing, SQS polling, event source mappings, and persistence.

## Recommended startup order

1. Build the SAM app.
2. Start `sam local start-lambda`.
3. Start `emulator-aws-sqs`.
4. Start `emulator-aws-lambda`.

## Example

### Example app

See [examples/sam-app/template.yaml](../examples/sam-app/template.yaml) and [examples/sam-app/app.py](../examples/sam-app/app.py).

### Build and run SAM

```bash
cd examples/sam-app
sam build
sam local start-lambda -t .aws-sam/build/template.yaml
```

### Start lambdad against that SAM endpoint

```bash
LAMBDA_SAM_TEMPLATE=examples/sam-app/.aws-sam/build/template.yaml \
LAMBDA_SAM_ENDPOINT=http://127.0.0.1:3001 \
LAMBDA_SQS_ENDPOINT=http://127.0.0.1:9324 \
make run
```

## Multi-service compose snippet

```yaml
services:
  lambdad:
    image: emulator-aws-lambda:local
    environment:
      LAMBDA_SAM_ENDPOINT: http://sam-local:3001
      LAMBDA_SQS_ENDPOINT: http://sqsd:9324
      LAMBDA_SAM_TEMPLATE: /workspace/.aws-sam/build/template.yaml
  sqsd:
    image: emulator-aws-sqs:local
  sam-local:
    image: public.ecr.aws/sam/build-python3.11:latest
```

The exact SAM container strategy depends on your local workflow. Many teams prefer to run `sam local start-lambda` directly on the host and point `LAMBDA_SAM_ENDPOINT` at it.
