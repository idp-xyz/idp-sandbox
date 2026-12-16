# idp-sandbox build and test entry points.
.PHONY: build vet test test-ci images office-image filecheck-image corpusgen-image test-integration e2e

build:
	go build -o bin/ ./cmd/...

vet:
	gofmt -l . | (! grep .) && go vet ./...

# The extractor's image (deploy/filecheck) and the test-only image that makes the corpus with python-docx, openpyxl, python-pptx, matplotlib and reportlab
# (deploy/corpusgen); pypdf is taken by its SHA-256 (fetch-wheel.sh).
filecheck-image:
	bash deploy/filecheck/fetch-wheel.sh
	bash deploy/filecheck/build.sh idp-sandbox-filecheck:dev

corpusgen-image:
	bash deploy/corpusgen/build.sh idp-sandbox-corpusgen:dev

# make test with the tests of the Python half in it: the wheel is fetched, the images are named, CI=true makes a skip a failure
test-ci:
	bash deploy/filecheck/fetch-wheel.sh
	CI=true IDP_SANDBOX_FILECHECK_IMAGE=idp-sandbox-filecheck:dev IDP_SANDBOX_CORPUSGEN_IMAGE=idp-sandbox-corpusgen:dev IDP_SANDBOX_OFFICE_IMAGE=idp-sandbox-office:1.0.159 $(MAKE) test

# tests/deploy reads the manifests of deploy/kubernetes and deploy/kubernetes-egress; it needs no cluster
test: vet
	go test -race ./internal/... ./tests/deploy/

# The runtime images are pulled by the operator, never by the service (a caller cannot make it fetch anything).
# the office run profile's image (ADR-0001 D14): officecli pinned by version and SHA-256, built offline
office-image:
	bash deploy/office/build.sh

images:
	bash deploy/pull-image.sh ghcr.io/idp-xyz/mirror:public.ecr.aws__docker__library__python__3.12-slim ghcr.io/idp-xyz/mirror:public.ecr.aws__docker__library__alpine__3.22

# Needs a Docker daemon and the python:3.12-slim and alpine:3.22 images (public.ecr.aws mirrors by default;
# IDP_SANDBOX_PYTHON_IMAGE / IDP_SANDBOX_SHELL_IMAGE override). Tries to escape the sandbox, for real.
test-integration: filecheck-image
	CI=$(CI) IDP_SANDBOX_OFFICE_IMAGE=idp-sandbox-office:1.0.159 IDP_SANDBOX_FILECHECK_IMAGE=idp-sandbox-filecheck:dev go test -count=1 -timeout 600s ./tests/integration/

# The sandbox behind the real idp-mcp gateway (needs ../idp-mcp and its fixture image).
e2e:
	bash deploy/e2e.sh
