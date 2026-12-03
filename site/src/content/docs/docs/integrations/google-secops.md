---
title: Google SecOps
description: Send the ARTEX audit log to Google Security Operations (Chronicle) with Vector.
sidebar:
  order: 16
---

:::caution[Preview]
Written against the [`artex.audit/v1` schema](/docs/audit-schema/) on `main`, not yet in a release. Routes here tail the JSONL files; anything under [Planned](#planned) is not built. See the [overview](/docs/integrations/).
:::

Google SecOps does not document an OTLP intake. The route below needs a custom log type and a parser (or a UDM mapping) on the SecOps side; see [Field mappings](/docs/integrations/field-mappings/) for the UDM fields.

## Vector

```yaml
sinks:
  secops:
    type: gcp_chronicle_unstructured
    inputs: [artex_by_stream.target, artex_by_stream.agent]
    customer_id: "${SECOPS_CUSTOMER_ID}"
    credentials_path: /etc/vector/secops-sa.json
    log_type: "${SECOPS_LOG_TYPE}"
    region: us
    encoding:
      codec: json
```

Use with the [Vector base config](/docs/integrations/vector/). The service account key file grants ingestion access; keep it out of ARTEX's data directory.

## Google Cloud Logging

Cloud Logging is a different product. Use the Ops Agent (`files` receiver with `parse_json`) or an OTel Collector with Google authentication; ARTEX does not post to it directly because it needs Google OAuth.

## Planned

:::note[Not built yet]
ARTEX has no HTTP sink today. This note describes what the issue proposes, and the setting names may change.
:::

**Webhook feed from ARTEX's HTTP sink** ([#386](https://github.com/SREsAreHumanToo/ARTEX-CC/issues/386)). A SecOps HTTPS webhook feed gives you an endpoint URL and a secret, and accepts newline-separated JSON, so the sink could post to it with two static headers (`X-goog-api-key` and `X-Webhook-Access-Key`) and no shipper. SecOps limits batches to 4 MB and deduplicates on content within a log type; `log.record.uid` makes each record distinct.

## Validation

- Vector sink: `vector validate` 0.62.0 passed with placeholder customer ID and log type.
- The webhook feed notes were written from Google documentation only. Nothing was sent to Google.
