def handler(event, context):
    failures = []
    for record in event.get("Records", []):
        if record.get("body") == "fail":
            failures.append({"itemIdentifier": record["messageId"]})

    if failures:
        return {"batchItemFailures": failures}

    return {
        "ok": True,
        "recordCount": len(event.get("Records", [])),
    }
