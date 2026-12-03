# Release checklist (local / private only — nothing is published, P-18)

- [ ] `make verify` green from a fresh clone
- [ ] All CI workflows green or explicitly marked blocked with reason
- [ ] docs/STATUS.md: every P0 acceptance row has evidence or is blocked with owner steps
- [ ] Threat model reviewed; no open critical/high findings
- [ ] LICENSE, NOTICE, docs/THIRD-PARTY.md current; license audit passes
- [ ] gitleaks clean on full history
- [ ] SBOM + checksums generated for local artifacts
- [ ] Physical watch/iPhone/Android test results recorded, or release labelled "prototype — hardware unverified"
