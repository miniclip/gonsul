# Some necessary variables
SRC=$(shell find . -type f -name '*.go' -not -path "./vendor/*")

# Application main and final binary locations
APP=cmd/gonsul.go
APP_BINARY=bin/gonsul

# These are the values we want to pass for VERSION
VERSION=$(shell git describe --abbrev=0 --always --tags)
BUILD_DATE=$(shell date -u +%Y%m%d.%H%M%S)

# Setup the -ldflags option for go build here, interpolate the variable values
LDFLAGS_APP=-ldflags "-X main.version=${VERSION} -X main.buildDate=${BUILD_DATE}"

# Builds the application
build:
	@echo "=== Building SRV ==="
	go build ${LDFLAGS_APP} -a -installsuffix cgo -o ${APP_BINARY} ${APP}
	@echo "=== Done ==="

# Validates the correct format of the code
fmt:
	@echo "=== Validating code compliance ==="
	@test -z "$$(gofmt -l -e ${SRC} | tee /dev/stderr)"
	@echo "=== Done ==="

# Runs our unit tests
test: fmt
	@echo "=== Running tests ==="
	go test ./...
	@echo "=== Done ==="

# Launches our environment
env:
	@echo "=== Running Environment ==="
	docker-compose up

# Lint our root folder Markdown files
MARKDOWNLINT := $(shell command -v markdownlint 2> /dev/null)
markdownlint:
ifdef MARKDOWNLINT
	@for FILE in CONTRIBUTING.md LICENCE.md README.md ; do \
		if test -f $$FILE ; then \
			$(MARKDOWNLINT) -c markdownlint.config $$FILE ; \
		fi \
	done
else
	@echo "Not executing Markdown linting: 'markdownlint' (https://github.com/DavidAnson/markdownlint) not available"
endif
.PHONY: markdownlint
