.PHONY: aceite test check docs

aceite:
	python3 scripts/aceite.py

test:
	go test -race -count=1 -p 1 ./...

check:
	python3 scripts/validate_traceability.py
	python3 scripts/check_status.py
	python3 scripts/check_public.py
	python3 scripts/check_skip_allowlist.py
	python3 scripts/check_licenses.py

docs:
	go generate ./...
