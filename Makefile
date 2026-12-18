SHELL := /bin/sh

.PHONY: check lint test usage

# Run before every commit: shellcheck + end-to-end tests.
check: lint test

# Static analysis (shellcheck is optional; a missing tool is reported, not fatal).
lint:
	@command -v shellcheck >/dev/null 2>&1 || { echo "shellcheck not installed, skipping lint"; exit 0; }
	shellcheck -s sh -e SC2012,SC2094 backup.sh tests/run_tests.sh

# End-to-end tests (no framework needed, runs under sh / bash / busybox ash).
test:
	./tests/run_tests.sh

usage:
	./backup.sh --help
