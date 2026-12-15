# ghcr.io/getculvert/culvert (client.md A10). GoReleaser's dockers_v2 puts each
# platform's static binary in the context under $TARGETPLATFORM/. Distroless: no shell, no package manager, non-root.
#
#   docker run --rm -it --network host -e CULVERT_TOKEN ghcr.io/getculvert/culvert http 3000
FROM gcr.io/distroless/static-debian12:nonroot
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/culvert /usr/local/bin/culvert
ENV CULVERT_HOME=/home/nonroot/.culvert CULVERT_NO_KEYCHAIN=1
ENTRYPOINT ["/usr/local/bin/culvert"]
