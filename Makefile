REPO ?= kubesphere
TAG ?= latest

IMAGE=${REPO}/ks-extension-upgrade:${TAG}
CRDS_IMAGE ?= ${REPO}/ks-extension-upgrade-crds:${TAG}

# Setting SHELL to bash allows bash commands to be executed by recipes.
# This is a requirement for 'setup-envtest.sh' in the test target.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

all: build

##@ Development

fmt: ## Run go fmt against code.
	go fmt ./...

vet: ## Run go vet against code.
	go vet ./...


##@ Build

build: ## Build binary.
	go build -o bin/ks-extension-upgrade

docker-build: ## Build docker image.
	docker build -t $(IMAGE) -f Dockerfile .

docker-push:  ## Push docker image. 
	docker push $(IMAGE)

docker-buildx-multi-arch:
	docker buildx build --push --platform=linux/amd64,linux/arm64  -t $(IMAGE) -f Dockerfile .

.PHONY: build-crds docker-build-crds docker-buildx-multi-arch-crds docker-push-crds docker-buildx-multi-arch-crds-push

build-crds: ## Build the standalone CRD hook binary.
	CGO_ENABLED=0 go build -trimpath -o bin/crd-upgrade ./cmd/crd-upgrade

docker-build-crds: ## Build the standalone CRD hook image locally.
	docker build -t $(CRDS_IMAGE) -f Dockerfile.crds .

docker-buildx-multi-arch-crds: ## Export both architectures locally; does not push.
	mkdir -p bin
	docker buildx build --platform=linux/amd64,linux/arm64 --output type=oci,dest=bin/ks-extension-upgrade-crds.tar -t $(CRDS_IMAGE) -f Dockerfile.crds .

docker-push-crds: ## Explicitly push a locally built CRD hook image.
	docker push $(CRDS_IMAGE)

docker-buildx-multi-arch-crds-push: ## Build and publish both CRD hook architectures.
	docker buildx build --push --platform=linux/amd64,linux/arm64 -t $(CRDS_IMAGE) -f Dockerfile.crds .

