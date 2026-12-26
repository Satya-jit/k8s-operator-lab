# Code generation is pinned, not `latest`: a floating controller-gen
# produces diffs nobody asked for, the same way a floating Terraform
# provider does. Bump CONTROLLER_TOOLS_VERSION deliberately, in its own PR.
CONTROLLER_TOOLS_VERSION ?= v0.22.0
CONTROLLER_GEN ?= go run sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)

.PHONY: manifests generate build vet
manifests: ## Generate CRD + RBAC + webhook manifests from kubebuilder markers.
	$(CONTROLLER_GEN) rbac:roleName=backupschedule-manager-role crd webhook paths="./..." \
		output:crd:artifacts:config=config/crd/bases output:rbac:artifacts:config=config/rbac \
		output:webhook:artifacts:config=config/webhook

generate: ## Generate DeepCopy methods.
	$(CONTROLLER_GEN) object paths="./..."

build: ## Build the manager binary.
	go build -o bin/manager ./cmd

vet: ## Static checks.
	go vet ./...
