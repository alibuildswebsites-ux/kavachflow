## Summary

<!-- What changes, and why is it needed? -->

## Scope

- [ ] Bug fix
- [ ] Feature
- [ ] Documentation
- [ ] Dependency or maintenance change
- [ ] Security-sensitive change

## Verification

- [ ] Tests added or updated where behavior changes
- [ ] `go test ./...`
- [ ] `go test -race ./...` (when relevant)
- [ ] `go vet ./...`
- [ ] `go build -buildvcs=false ./...`
- [ ] Integration tests run, or the reason they were not run is stated
- [ ] Documentation and configuration references updated

Commands run and results:

## Risk and compatibility

<!-- Explain API, database migration, authorization, secrets, sandbox, and operational impact. -->

## Checklist

- [ ] No credentials, secrets, or private data included
- [ ] Model output and retrieved content remain untrusted
- [ ] Default-deny permissions and owner approval rules are preserved
- [ ] Claims in the PR description are supported by evidence
