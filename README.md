# emulator-aws-lambda

`emulator-aws-lambda` is a practical local AWS Lambda emulator for integration testing. It does not try to reimplement the Lambda runtime platform. In v1 it uses `sam local start-lambda` as the execution backend and adds the missing local control-plane and orchestration pieces needed for emulator-stack workflows.

The primary target is local flows like:

`S3 upload -> S3 notification -> SNS topic -> SQS queue -> Lambda -> DynamoDB`

## What v1 supports

Supported Lambda APIs:

- `Invoke`
- `GetFunctionConfiguration`
- `ListFunctions`
- `CreateEventSourceMapping`
- `ListEventSourceMappings`
- `GetEventSourceMapping`
- `DeleteEventSourceMapping`

Supported event sources:

- Amazon SQS only

Supported execution backends:

- `sam local start-lambda` only

Persistence:

- SQLite-backed function registry
- SQLite-backed event source mappings
- SQLite-backed failure records
- persisted state across container restarts

SQS mapping behavior:

- emulator-owned SQS polling
- batch delivery
- delete-on-success
- visibility-timeout-based retry
- partial batch failure via `ReportBatchItemFailures`
- SQS failure destinations
- local failure inspection endpoint: `GET /_local/v1/failures`

## Compatibility matrix

| Capability | Status | Notes |
| --- | --- | --- |
| AWS SDK for Go v2 invoke/list/get-config | Supported | Covered by process tests |
| AWS SDK for Go v2 SQS event source mapping CRUD | Supported | Covered by process tests |
| AWS CLI invoke/list/get-config/mapping CRUD | Supported where practical | Smoke script included |
| SAM template discovery | Supported | `AWS::Serverless::Function` and `AWS::Lambda::Function` |
| Static function config fallback | Supported | YAML file |
| SQS partial batch failure | Supported | `ReportBatchItemFailures` only |
| Lambda versions and aliases | Not supported | non-empty qualifiers fail fast |
| CreateFunction / UpdateFunctionCode | Not supported | template or static config only |
| Streams / Kinesis / DynamoDB stream mappings | Not supported | SQS only in v1 |

## Quick start

### Prerequisites

- Go 1.25+
- Docker
- AWS SAM CLI
- AWS CLI if you want CLI smoke tests
- sibling `emulator-aws-sqs` repo available for end-to-end local stack work

### Build

```bash
make build
```

### Run

Foreground:

```bash
LAMBDA_SAM_TEMPLATE=examples/sam-app/template.yaml \
LAMBDA_SQS_ENDPOINT=http://127.0.0.1:9324 \
LAMBDA_SAM_ENDPOINT=http://127.0.0.1:3001 \
make run
```

Background dev workflow:

```bash
make dev-up
make dev-down
```

Default runtime values:

- endpoint: `http://127.0.0.1:3002`
- region: `us-east-1`
- account id: `000000000000`
- local test credentials: `test` / `test`
- SQLite DB: `lambda.db`

### Verify the endpoint

```bash
export AWS_ACCESS_KEY_ID=test
export AWS_SECRET_ACCESS_KEY=test
export AWS_DEFAULT_REGION=us-east-1

aws --endpoint-url http://127.0.0.1:3002 lambda list-functions
```

## SAM-backed workflow

1. Start SAM:

```bash
cd examples/sam-app
sam build
sam local start-lambda -t .aws-sam/build/template.yaml
```

2. Start `emulator-aws-sqs`.
3. Start `emulator-aws-lambda` with `LAMBDA_SAM_TEMPLATE` pointed at the same built template.
4. Create an SQS queue.
5. Create a Lambda event source mapping to that queue.
6. Send messages to the queue and let `lambdad` invoke the function through SAM.

## Health and debug endpoints

- `GET /healthz`
- `GET /_local/v1/failures`

## Tests

Run all Go tests:

```bash
make test
```

Run process-level integration tests only:

```bash
make test-integration
```

Run the AWS CLI smoke workflow against already-running `lambdad` and `sqsd` instances:

```bash
make test-cli
```

## Docs

- [Architecture](docs/architecture.md)
- [Known limitations](docs/known-limitations.md)
- [SAM integration](docs/sam-integration.md)
- [SQS event source mappings](docs/sqs-event-source-mapping.md)
