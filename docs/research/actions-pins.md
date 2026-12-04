# Pinned GitHub Actions — currency audit

Audited: 2026-12-04 (UTC). Method: `gh api repos/<owner>/<repo>/releases/latest` for the latest release
tag, `gh api repos/<owner>/<repo>/git/ref/tags/<tag>` (annotated tags dereferenced via `object.url`) to
resolve tag → commit SHA, compared against the SHA pinned in each `uses:` line. Read-only research; no
workflow files were modified.

Distinct actions across `.github/workflows/*.yml` (checkout, setup-go, setup-node, setup-java,
upload-artifact, download-artifact, pnpm/action-setup, reactivecircus/android-emulator-runner).

| Workflow(s) | Action | Pinned tag | Pinned SHA ok? | Latest tag | Latest SHA | Breaking notes |
|---|---|---|---|---|---|---|
| android.yml, apple-simulator.yml, linux-core.yml, oci-integration.yml, security.yml | actions/checkout | v7.0.1 | ✅ matches tag | v7.0.1 | `3d3c42e5aac5ba805825da76410c181273ba90b1` | none — already latest |
| linux-core.yml, security.yml | pnpm/action-setup | v6.1.1 | ✅ matches tag | v6.1.1 | `73e46992e05b19abd31f2f3c20e0e7370d762115` | none — already latest |
| apple-simulator.yml, linux-core.yml, oci-integration.yml, security.yml | actions/setup-go | v7.1.0 | ✅ matches tag | v7.1.0 | `d8cbb8045d7f43706b9177cceb36c1f91a6644d5` | none — already latest |
| linux-core.yml, security.yml | actions/setup-node | v7.2.0 | ✅ matches tag | v7.2.0 | `8fccf151e3ba8038c300f83b40c8fd1e94f9c5ce` | none — already latest |
| android.yml, apple-simulator.yml, linux-core.yml, security.yml | actions/upload-artifact | v7.0.2 | ✅ matches tag | v7.0.2 | `cf430e030ddbb5b0abf93d22962f4752f3646cd9` | none — already latest |
| linux-core.yml | actions/download-artifact | v8.0.2 | ✅ matches tag | v8.0.2 | `9000827ccba6bdab643e8b6fd33ac0654aef8333` | none — already latest |
| android.yml | actions/setup-java | v6.3.0 | ✅ matches tag | v6.3.0 | `d1374f8ac74474200d16ef8ecee22c7ae7a51880` | none — already latest |
| android.yml | reactivecircus/android-emulator-runner | v2.38.0 | ✅ matches tag | v2.38.0 | `a421e43855164a8197daf9d8d40fe71c6996bb0d` | none — already latest |

## Summary

- Every pinned SHA resolves to exactly the commit tagged in its trailing `# vX` comment — no mismatch,
  no repinned-but-renamed tags, no suspicious retagging found.
- Every pin is already on the **latest release** of its action, so there are no minor/patch bumps
  (and no major bumps) pending. Consequently there are no release-page breaking-change notes
  (e.g. Node runtime bumps) to gate anything.

## Diff for safe minor/patch bumps

None required — all pins are current. Nothing to apply:

```diff
```

## Follow-ups

- Re-run this audit periodically (e.g. Dependabot `versioning-api: git-tags` grouped updates would
  automate it); the `# vX` comments make any future bot PR easy to review.
