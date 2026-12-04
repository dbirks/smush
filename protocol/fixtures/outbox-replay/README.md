# Outbox replay requests

Each JSON file contains an Android `OutboxItem` (including its serialized JSON payload), a fake app UUID, and the expected HTTP request. The Go API contract test and Android core test consume these same files. `{{appUuid}}` in a request path or query is replaced with `appUuid` by the Android test and with the deployed app's actual `apps.id` by the Go test. The aliases and all identifiers are synthetic. JSON bodies are compared structurally; query parameters and headers are compared by name and value.
