FROM alpine:3.24@sha256:f59abe656b692d901e184be3445e084786602108599d2a51d229c0f5a48c71bf

RUN apk add --no-cache ca-certificates git

# GoReleaser stages the cross-compiled executables by target platform.
ARG TARGETPLATFORM
COPY ${TARGETPLATFORM}/meister /usr/local/bin/meister
RUN meister --version && git --version && test -s /etc/ssl/certs/ca-certificates.crt

# GitLab Runner must be able to supply its own shell command.
CMD ["meister", "--help"]
