default: build

.PHONY: build generate test testacc docs lint

build:
	go build ./...

generate:
	go run ./tools/generate -spec api/openapi.json -out internal/provider/catalog.json

test:
	go test ./... -timeout 5m

# Requires NETBOX_SERVER_URL and NETBOX_API_TOKEN pointing at a disposable
# NetBox instance.
testacc:
	TF_ACC=1 go test ./internal/provider/ -v -timeout 60m

docs:
	go run github.com/hashicorp/terraform-plugin-docs/cmd/tfplugindocs@latest generate --provider-name netbox

lint:
	go vet ./...
	gofmt -l .
