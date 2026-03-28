# Architecture

## Summary

`lambdad` is a local Lambda-compatible control-plane service. It persists function metadata and event source mappings, proxies invokes to SAM local, and owns SQS polling plus failure handling.

## Main components

- `cmd/lambdad`
  - process bootstrap, config, logging, storage init, service wiring
- `internal/api/lambda`
  - Lambda-compatible HTTP surface for the supported APIs
- `internal/service/functions`
  - function registry sync, list, resolve, and configuration reads
- `internal/service/invoke`
  - invoke orchestration and backend readiness checks
- `internal/service/eventsourcemapping`
  - SQS event source mapping CRUD and validation
- `internal/backend/sam`
  - adapter that forwards Lambda invokes to `sam local start-lambda`
- `internal/poller/sqs`
  - poller workers, batching, partial failure handling, delete-on-success, retries, failure destinations
- `internal/storage/sqlite`
  - persisted functions, mappings, leases, and failure records

## Function registry model

- Public function identity is `FunctionName`.
- Stable local ARN format is `arn:aws:lambda:{region}:{account}:function:{FunctionName}`.
- For SAM-discovered functions:
  - public name is `Properties.FunctionName` when it is a literal string
  - otherwise public name falls back to the SAM logical resource ID
  - backend target is always the logical resource ID
- For static config:
  - public name is `functionName`
  - backend target is `backendTarget`, or falls back to `logicalId`, then `functionName`

## Persistence

SQLite stores:

- `functions`
- `event_source_mappings`
- `poller_leases`
- `invocation_failures`

Restart behavior:

- functions are reloaded from SAM template and static config if configured
- persisted mappings are reloaded from SQLite
- enabled mappings resume polling after lease acquisition

## Invoke flow

1. Client calls `Invoke` against `lambdad`.
2. `lambdad` resolves the public function identifier to registry metadata.
3. `lambdad` forwards the invoke to SAM using the persisted backend target.
4. Response headers and payload are relayed back to the caller.

## SQS mapping flow

1. Client creates an event source mapping against an SQS queue ARN.
2. `lambdad` validates the function and queue metadata.
3. Mapping is persisted.
4. A poller worker acquires a short renewable lease and starts receiving messages from SQS.
5. The worker builds an AWS-shaped SQS event payload and invokes the target function through SAM.
6. Successful records are deleted.
7. Failed records remain in SQS until visibility timeout expiry and may also be sent to a configured SQS failure destination.

## Failure handling

- full invoke failure: no source messages deleted
- partial batch response:
  - only records not listed in `batchItemFailures` are deleted
  - failed records remain for retry
- invalid partial batch response:
  - treated as full-batch failure
- every failed record attempt is persisted in `invocation_failures`
- optional `DestinationConfig.OnFailure` publishes failure envelopes to an SQS queue
