# SQS event source mappings

## Supported API surface

- `CreateEventSourceMapping`
- `ListEventSourceMappings`
- `GetEventSourceMapping`
- `DeleteEventSourceMapping`

## Supported fields

- `FunctionName`
- `EventSourceArn`
- `Enabled`
- `BatchSize`
- `MaximumBatchingWindowInSeconds`
- `FunctionResponseTypes`
- `DestinationConfig.OnFailure.Destination`

## Validation rules

- only SQS queue ARNs are accepted
- queue must exist
- function must exist in the local registry
- queue visibility timeout must be greater than or equal to function timeout
- when `BatchSize > 10`, `MaximumBatchingWindowInSeconds` must be at least `1`
- only `FunctionResponseTypes=["ReportBatchItemFailures"]` is supported
- only SQS failure destinations are supported

## Runtime behavior

- workers poll SQS directly through the sibling SQS emulator API
- batches can span multiple `ReceiveMessage` calls when `BatchSize > 10`
- event payload matches the AWS SQS event shape closely enough for common Lambda libraries
- successful records are deleted
- failed records are left in the queue and retried after visibility timeout expiry

## Partial batch failures

If the function returns:

```json
{
  "batchItemFailures": [
    { "itemIdentifier": "message-id-1" }
  ]
}
```

Then only records not listed in `batchItemFailures` are deleted.

Invalid `batchItemFailures` responses are treated as full-batch failure.

## Failure destinations

If `DestinationConfig.OnFailure.Destination` is configured with an SQS queue ARN:

- each failed record attempt is written to that destination queue
- the failure envelope includes mapping UUID, function ARN, event source ARN, error type, error message, receive count, and the original SQS record

All failed attempts are also persisted locally and exposed through:

```bash
curl http://127.0.0.1:3002/_local/v1/failures
```
