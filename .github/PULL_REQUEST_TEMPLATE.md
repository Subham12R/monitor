## Summary

Describe what changed and why.

## Checklist

- [ ] `gofmt -l cmd internal` is clean
- [ ] `go vet ./...` and `go test -race ./...` pass
- [ ] `PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover -s deploy -p 'test_*.py'` passes (if `deploy/` changed)
- [ ] `cd web/build && npm run build` ran and updated `web/` assets match (if `web/src/` or `web/build/` changed)
- [ ] `monitor.example.yaml` and docs updated (if config or deployment changed)
