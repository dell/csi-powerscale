# Copyright © 2026 Dell Inc. or its subsidiaries. All Rights Reserved.
#
# Dell Technologies, Dell and other trademarks are trademarks of Dell Inc.
# or its subsidiaries. Other trademarks may be trademarks of their respective 
# owners.

include overrides.mk
include helper.mk
YQ ?= yq

# Image metadata is sourced from the monorepo release configuration.
RELEASE_CONFIG ?= ../../.github/configs/release-config.yaml
RELEASE_COMPONENT ?= csi-isilon
IMAGE_VERSION ?= $(shell $(YQ) -r '.phases[].components[] | select(.name == "$(RELEASE_COMPONENT)") | .version // ""' "$(RELEASE_CONFIG)" 2>/dev/null | sed 's/^v//')
IMAGE_RELEASE ?= $(shell $(YQ) -r '.version // ""' "$(RELEASE_CONFIG)" 2>/dev/null | sed 's/^v//')
-include ../csm/config/image-metadata.mk



images: copy-csm-common vendor generate
	$(eval include csm-common.mk)
	@echo "Building: $(IMAGE_REGISTRY)/$(IMAGE_NAME):$(IMAGE_TAG)"
	$(BUILDER) build --pull $(NOCACHE) -t "$(IMAGE_REGISTRY)/$(IMAGE_NAME):$(IMAGE_TAG)" --build-arg GOIMAGE=$(DEFAULT_GOIMAGE) --build-arg BASEIMAGE=$(CSM_BASEIMAGE) --build-arg VERSION=$(IMAGE_VERSION_ARG) --build-arg RELEASE=$(IMAGE_RELEASE_ARG) .
images-no-cache:
	@echo "Building with --no-cache ..."
	@make images NOCACHE=--no-cache

push:
	@echo "Pushing: $(IMAGE_REGISTRY)/$(IMAGE_NAME):$(IMAGE_TAG)"
	$(BUILDER) push "$(IMAGE_REGISTRY)/$(IMAGE_NAME):$(IMAGE_TAG)"
