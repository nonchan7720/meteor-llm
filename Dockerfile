# The meteor-llm image. goreleaser builds it from the linux binaries it built (dockers_v2 puts each
# platform's binary in <os>/<arch>/ of the build context): `mise run release:snapshot` builds it
# locally. The base is distroless static (CA certificates, tzdata, the nonroot user, no shell).
FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5

ARG TARGETPLATFORM
COPY ${TARGETPLATFORM}/meteor-llm /usr/local/bin/meteor-llm
COPY LICENSE THIRD_PARTY_NOTICES.md /usr/share/doc/meteor-llm/

# numeric, so a runtime can check it is not root (Kubernetes runAsNonRoot): the base image's nonroot
USER 65532:65532
EXPOSE 4000
ENTRYPOINT ["/usr/local/bin/meteor-llm"]
CMD ["proxy"]
