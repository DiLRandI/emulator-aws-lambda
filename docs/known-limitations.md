# Known limitations

- v1 supports only SQS event source mappings.
- `sam local start-lambda` is the only execution backend.
- `CreateFunction`, `UpdateFunctionCode`, zip packaging flows, and image flows are not implemented.
- versions, aliases, and non-empty qualifiers are not supported.
- only SQS `DestinationConfig.OnFailure` destinations are supported.
- failure destinations are practical local hooks, not full Lambda destinations fidelity.
- failure destination messages are emitted for failed delivery attempts; they are not gated by a maximum receive count policy in `lambdad`.
- queue visibility is not extended mid-invoke.
- template discovery supports literal scalar function metadata only.
- template and static config discovery are load-on-start, not hot-reloaded.
- CloudWatch Logs, X-Ray, IAM enforcement, VPC behavior, layers, extensions lifecycle, and provisioned concurrency are out of scope.
