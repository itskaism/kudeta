# syntax=docker/dockerfile:1
#
# Runtime image (no compilation inside the image): install common tools only and ship
# a **pre-built Linux single binary**. The binary is cross-compiled by the CI binaries
# job (pure Go, no QEMU) and placed at dist/<TARGETARCH>/kudeta in the build context.
# This way multi-arch builds only need to emulate the apt layer for arm64 instead of
# emulating the Next/Go compilation, which is much faster.
#
# To build the image manually, prepare the binary yourself first:
#   cd web && npm run build:static && cd ..
#   rsync -a --delete web/out/ server/webui/dist/
#   CGO_ENABLED=0 GOARCH=amd64 go build -tags embedui -o dist/amd64/kudeta ./cmd/kudeta
#   docker build -t kudeta:local .
# sliver-client only: the server runs outside the box.
# Base images are pinned by manifest-list digest so a retag cannot change the build;
# the readable tag stays in the trailing comment. Bump deliberately:
#   docker buildx imagetools inspect golang:1.26.12-bookworm
# golang:1.26.12-bookworm
FROM golang:1.26.12-bookworm@sha256:894a46c48505f54cdf650e6dec666abde7098f90454bdeba9a7d2866d18f9870 AS sliver
ARG SLIVER_TAG=v1.7.7
RUN git clone --quiet --depth 1 --branch "$SLIVER_TAG" https://github.com/BishopFox/sliver /src \
 && cd /src && CGO_ENABLED=0 GOOS=linux go build -mod=vendor -trimpath -tags go_sqlite,client -o /sliver-client ./client

# The small relay has no target-dialing interface; the private executor network
# can reach only its engagement gateway's Unix socket.
FROM golang:1.26.12-bookworm@sha256:894a46c48505f54cdf650e6dec666abde7098f90454bdeba9a7d2866d18f9870 AS executor-relay

WORKDIR /src
COPY go.mod go.sum ./
COPY scope/ ./scope/
COPY egress/ ./egress/
COPY workspacepath/ ./workspacepath/
COPY cmd/kudeta-egress-relay/ ./cmd/kudeta-egress-relay/
COPY cmd/kudeta-files/ ./cmd/kudeta-files/
COPY cmd/kudeta-mcp-server/ ./cmd/kudeta-mcp-server/
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /kudeta-egress-relay ./cmd/kudeta-egress-relay
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /kudeta-files ./cmd/kudeta-files
RUN CGO_ENABLED=0 GOOS=linux GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /kudeta-mcp-server ./cmd/kudeta-mcp-server

# python:3.12-slim-bookworm
FROM python:3.12-slim-bookworm@sha256:e697c81897302a4c4333bade000d98038fbb21eb064f8ee1fd42d02ebcd9d337
ARG TARGETARCH
# Common tools: ripgrep / curl / vim, plus a set of recon staples (add/remove as needed).
# Node 24.x Active LTS comes from NodeSource: bookworm's apt nodejs is 18 and Node 20 is EOL.
RUN sed -i 's/^Components: main$/Components: main contrib/' /etc/apt/sources.list.d/debian.sources \
    && apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates ripgrep curl wget vim git jq unzip \
      dnsutils iputils-ping netcat-openbsd inetutils-telnet whois nmap \
      masscan whatweb gobuster dnsrecon gcc g++ libc6-dev proxychains4 hashcat john bubblewrap mingw-w64 nasm \
      checksec binwalk apktool default-jre-headless gdb smbclient samba-common-bin ldap-utils \
      wine wine64 file binutils poppler-utils procps sqlite3 awscli adb android-sdk-platform-tools android-sdk-build-tools \
    && curl -fsSL https://deb.nodesource.com/setup_24.x | bash - \
    && apt-get install -y --no-install-recommends nodejs \
    && rm -rf /var/lib/apt/lists/*
# Web-recon toolbox (drost-community take 1, #100): pinned release binaries installed
# into /usr/local/bin so hunt workers can run them directly through their Bash tool.
# Versions pinned per tool; upgrade deliberately. sqlmap is a python checkout (no
# release binaries) symlinked into PATH.
ARG NUCLEI_VERSION=v3.11.1
ARG HTTPX_VERSION=v1.12.0
ARG SUBFINDER_VERSION=v2.17.0
ARG KATANA_VERSION=v1.8.0
ARG FFUF_VERSION=v2.3.0
ARG DALFOX_VERSION=v3.2.4
RUN set -eux; \
    base="https://github.com"; \
    pd_fetch() { repo="$1"; ver="$2"; name="$3"; nov="${ver#v}"; \
      curl -fsSL "$base/$repo/releases/download/$ver/${name}_${nov}_linux_${TARGETARCH}.zip" -o /tmp/t.zip \
      && unzip -o -q /tmp/t.zip -d /tmp/td \
      && find /tmp/td -type f -name "$name" -exec install -m 0755 {} /usr/local/bin/ \; \
      && rm -rf /tmp/t.zip /tmp/td; }; \
    case "$TARGETARCH" in amd64) FFUF_ARCH=amd64; DALFOX_ARCH=x86_64;; arm64) FFUF_ARCH=arm64; DALFOX_ARCH=aarch64;; esac; \
    pd_fetch projectdiscovery/nuclei "$NUCLEI_VERSION" nuclei; \
    pd_fetch projectdiscovery/httpx "$HTTPX_VERSION" httpx; \
    install -D -m 0755 /usr/local/bin/httpx /usr/local/libexec/kudeta-httpx; \
    pd_fetch projectdiscovery/subfinder "$SUBFINDER_VERSION" subfinder; \
    pd_fetch projectdiscovery/katana "$KATANA_VERSION" katana; \
    tar_fetch() { url="$1"; name="$2"; \
      curl -fsSL "$url" -o /tmp/t.tgz \
      && mkdir -p /tmp/td && tar -xzf /tmp/t.tgz -C /tmp/td \
      && find /tmp/td -type f -name "$name" -exec install -m 0755 {} /usr/local/bin/ \; \
      && rm -rf /tmp/t.tgz /tmp/td; }; \
    tar_fetch "$base/ffuf/ffuf/releases/download/$FFUF_VERSION/ffuf_${FFUF_VERSION#v}_linux_${FFUF_ARCH}.tar.gz" ffuf; \
    tar_fetch "$base/hahwul/dalfox/releases/download/$DALFOX_VERSION/dalfox-${DALFOX_VERSION}-linux-${DALFOX_ARCH}-musl.tar.gz" dalfox; \
    git clone --quiet --depth 1 https://github.com/sqlmapproject/sqlmap /opt/sqlmap \
      && rm -rf /opt/sqlmap/.git; \
    ln -s /opt/sqlmap/sqlmap.py /usr/local/bin/sqlmap; \
    nuclei -version >/dev/null; httpx -version; subfinder -version; katana -version; \
    ffuf -V >/dev/null; dalfox --version >/dev/null 2>&1 || true; sqlmap --version >/dev/null

# bbot recursive recon orchestrator (#117): blacklanternsecurity/bbot, AGPL-3.0
# (same license as KUDETA; standalone CLI dependency, not linked code). Pinned
# version, own venv to isolate from the image python. Module dependencies are
# preinstalled (--install-all-deps) so scans never need pip at runtime, which
# would fail under a program's egress allowlist.
ARG BBOT_VERSION=3.0.2
RUN set -eux; \
    python -m venv /opt/bbot; \
    /opt/bbot/bin/pip install --no-cache-dir "bbot==${BBOT_VERSION}"; \
    ln -s /opt/bbot/bin/bbot /usr/local/bin/bbot; \
    bbot -y --install-all-deps; \
    bbot --version >/dev/null; \
    bbot --dry-run -t example.com -m wafw00f,paramminer_getparams,lightfuzz,sslcert,gowitness >/dev/null 2>&1 || true; \
    bbot --dry-run -t example.com -m wafw00f,paramminer_getparams,lightfuzz,sslcert,gowitness --no-color >/tmp/bbot-dry.log 2>&1 || true; \
    ! grep -qE "Installing|ERRR|CRITICAL" /tmp/bbot-dry.log || { cat /tmp/bbot-dry.log; exit 1; }


# Preinstall Playwright MCP and CLI (globally) so no npx network download is needed at runtime.
# patchright = patched Playwright chromium: no navigator.webdriver, fewer CDP tells.
# Install Chromium ONCE via patchright (--with-deps), relocate to /opt/kudeta-browser
# (because the executor hides /root), and remove /root/.cache/ms-playwright to avoid
# shipping duplicate Chromium copies (~1.5 GB savings).
RUN npm install -g @playwright/mcp@0.0.84 @playwright/cli@latest playwright@latest patchright@1.64.2 \
    && playwright-cli --help \
    && apt-get update && apt-get install -y --no-install-recommends libnss3-tools \
    && patchright install --with-deps chromium \
    && node -e "const fs=require('fs'),path=require('path'); const p=require('/usr/lib/node_modules/patchright'); fs.cpSync(path.dirname(p.chromium.executablePath()),'/opt/kudeta-browser',{recursive:true});" \
    && test -x /opt/kudeta-browser/chrome \
    && npm cache clean --force \
    && rm -rf /root/.npm /root/.cache/ms-playwright /var/lib/apt/lists/*
WORKDIR /app
# Offensive tooling beyond recon: AD/SMB, web fuzzing helpers, tunnels, WAF
# fingerprinting and a curl that impersonates a real browser.
ARG CHISEL_VERSION=v1.12.0
ARG LIGOLO_VERSION=v0.9.2
ARG CURL_IMPERSONATE_VERSION=v2.3.2
ARG IMPACKET_VERSION=0.13.1
ARG RESPONDER_COMMIT=424fbe53d6a61824e3c7685fe5f69668721b821e
ARG MITM6_VERSION=0.3.0
ARG PWNTOOLS_VERSION=4.15.0
ARG ROPGADGET_VERSION=7.7
ARG ARJUN_VERSION=2.2.7
ARG FRIDA_TOOLS_VERSION=14.11.0
ARG OBJECTION_VERSION=1.12.5
ARG APKID_VERSION=3.2.0
ARG PROWLER_VERSION=5.47.0
ARG AZURE_CLI_VERSION=2.91.0
ARG THEHARVESTER_VERSION=4.11.1
RUN set -eux; \
    git_pin() { repo="$1"; dir="$2"; commit="$3"; \
      mkdir -p "$dir" \
      && git -C "$dir" init -q \
      && git -C "$dir" remote add origin "$repo" \
      && (git -C "$dir" fetch --quiet --depth 1 origin "$commit" \
          || git -C "$dir" fetch --quiet --filter=blob:none origin \
          || git -C "$dir" fetch --quiet origin) \
      && git -C "$dir" checkout -q "$commit" \
      && rm -rf "$dir/.git"; }; \
    pip install --no-cache-dir "impacket==${IMPACKET_VERSION}" wafw00f pyyaml certipy-ad bloodhound nodriver mcp; \
    # netexec is not on PyPI for this base image; build from source. \
    pip install --no-cache-dir "git+https://github.com/Pennyw0rth/NetExec"; \
    pip install --no-cache-dir "mitm6==${MITM6_VERSION}"; \
    # PyPI `Responder` is Kenneth Reitz's HTTP framework, not lgandx's poisoner. \
    git_pin https://github.com/lgandx/Responder /opt/responder "$RESPONDER_COMMIT"; \
    cd /opt/responder \
      && pip install --no-cache-dir -r requirements.txt \
      && printf '#!/bin/sh\ncd /opt/responder && exec python3 Responder.py "$@"\n' > /usr/local/bin/responder \
      && chmod +x /usr/local/bin/responder && cd /; \
    pip install --no-cache-dir "pwntools==${PWNTOOLS_VERSION}" "ROPGadget==${ROPGADGET_VERSION}" "arjun==${ARJUN_VERSION}"; \
    pip install --no-cache-dir "frida-tools==${FRIDA_TOOLS_VERSION}" "objection==${OBJECTION_VERSION}" "apkid==${APKID_VERSION}"; \
    # prowler and azure-cli hard-pin incompatible azure-keyvault-keys builds, and
    # theHarvester pins its own aiohttp/requests set. Give each its own venv.
    for pkg in prowler azure-cli theHarvester; do python3 -m venv "/opt/$pkg"; done; \
    /opt/prowler/bin/pip install --no-cache-dir "prowler==${PROWLER_VERSION}" \
      && ln -s /opt/prowler/bin/prowler /usr/local/bin/prowler; \
    /opt/azure-cli/bin/pip install --no-cache-dir "azure-cli==${AZURE_CLI_VERSION}" \
      && ln -s /opt/azure-cli/bin/az /usr/local/bin/az; \
    /opt/theHarvester/bin/pip install --no-cache-dir "git+https://github.com/laramies/theHarvester@${THEHARVESTER_VERSION}" \
      && ln -s /opt/theHarvester/bin/theHarvester /usr/local/bin/theHarvester; \
    # impacket 0.13 ships no console scripts; take the matching sdist examples and
    # expose them under the conventional impacket-<Name> names. \
    mkdir -p /opt/impacket-examples; \
    curl -fsSL "https://files.pythonhosted.org/packages/source/i/impacket/impacket-${IMPACKET_VERSION}.tar.gz" -o /tmp/impacket.tgz; \
    tar -xzf /tmp/impacket.tgz -C /opt/impacket-examples --strip-components=2 "impacket-${IMPACKET_VERSION}/examples"; \
    for f in /opt/impacket-examples/*.py; do \
      name=$(basename "$f" .py); \
      printf '#!/bin/sh\nexec python3 /opt/impacket-examples/%s.py "$@"\n' "$name" > "/usr/local/bin/impacket-$name"; \
      chmod +x "/usr/local/bin/impacket-$name"; \
    done; \
    rm -f /tmp/impacket.tgz; \
    # Only the wordlists the skills name, not the 200 MB SecLists tree. \
    mkdir -p /usr/share/seclists/Discovery/Web-Content /usr/share/seclists/Discovery/DNS; \
    base=https://raw.githubusercontent.com/danielmiessler/SecLists/master; \
    for f in Discovery/Web-Content/raft-small-directories.txt Discovery/Web-Content/common.txt \
             Discovery/Web-Content/raft-small-words.txt Discovery/DNS/subdomains-top1million-5000.txt; do \
      curl -fsSL "$base/$f" -o "/usr/share/seclists/$f"; \
    done; \
    case "$TARGETARCH" in \
      amd64) CI_ARCH=x86_64; CH_ARCH=amd64; LG_ARCH=amd64 ;; \
      arm64) CI_ARCH=aarch64; CH_ARCH=arm64; LG_ARCH=arm64 ;; \
    esac; \
    curl -fsSL "https://github.com/lexiforest/curl-impersonate/releases/download/${CURL_IMPERSONATE_VERSION}/curl-impersonate-${CURL_IMPERSONATE_VERSION}.${CI_ARCH}-linux-gnu.tar.gz" -o /tmp/ci.tgz; \
    mkdir -p /opt/curl-impersonate; tar -xzf /tmp/ci.tgz -C /opt/curl-impersonate; \
    curl -fsSL "https://github.com/jpillora/chisel/releases/download/${CHISEL_VERSION}/chisel_${CHISEL_VERSION#v}_linux_${CH_ARCH}.gz" -o /tmp/chisel.gz \
      && gunzip -c /tmp/chisel.gz > /usr/local/bin/chisel && chmod +x /usr/local/bin/chisel; \
    curl -fsSL "https://github.com/nicocha30/ligolo-ng/releases/download/${LIGOLO_VERSION}/ligolo-ng_agent_${LIGOLO_VERSION#v}_linux_${LG_ARCH}.tar.gz" -o /tmp/lga.tgz \
      && tar -xzf /tmp/lga.tgz -C /usr/local/bin agent && chmod +x /usr/local/bin/agent; \
    curl -fsSL "https://github.com/nicocha30/ligolo-ng/releases/download/${LIGOLO_VERSION}/ligolo-ng_proxy_${LIGOLO_VERSION#v}_linux_${LG_ARCH}.tar.gz" -o /tmp/lgp.tgz \
      && tar -xzf /tmp/lgp.tgz -C /usr/local/bin proxy && chmod +x /usr/local/bin/proxy; \
    curl -fsSL "https://github.com/projectdiscovery/interactsh/releases/download/v1.4.1/interactsh-client_1.4.1_linux_${CH_ARCH}.zip" -o /tmp/oob.zip \
      && unzip -o -q /tmp/oob.zip interactsh-client -d /usr/local/bin \
      && curl -fsSL "https://github.com/projectdiscovery/interactsh/releases/download/v1.4.1/interactsh-server_1.4.1_linux_${CH_ARCH}.zip" -o /tmp/oobs.zip \
      && unzip -o -q /tmp/oobs.zip interactsh-server -d /usr/local/bin \
      && chmod +x /usr/local/bin/interactsh-client /usr/local/bin/interactsh-server; \
    if [ "$CH_ARCH" = amd64 ]; then \
      curl -fsSL "https://github.com/ropnop/kerbrute/releases/download/v1.0.3/kerbrute_linux_amd64" -o /usr/local/bin/kerbrute \
        && chmod +x /usr/local/bin/kerbrute; \
    fi; \
    case "$CH_ARCH" in amd64) LP=linpeas_linux_amd64 ;; arm64) LP=linpeas_linux_arm64 ;; esac; \
    curl -fsSL "https://github.com/peass-ng/PEASS-ng/releases/latest/download/$LP" -o /usr/local/bin/linpeas \
      && chmod +x /usr/local/bin/linpeas; \
    curl -fsSL https://github.com/DominicBreuker/pspy/releases/download/v1.2.1/pspy64 -o /usr/local/bin/pspy \
      && chmod +x /usr/local/bin/pspy; \
    # Payload build path (research: edr-payload-2026): sRDI for mapped-only DLLs,
    # Donut for .NET, mingw/nasm for static PE/PIC.
    # Free egress: userspace WireGuard (wireproxy) + WARP registration (wgcf).
    case "$CH_ARCH" in amd64) WP=amd64 ;; arm64) WP=arm64 ;; esac; \
    curl -fsSL "https://github.com/pufferffish/wireproxy/releases/download/v1.1.3/wireproxy_linux_${WP}.tar.gz" -o /tmp/wp.tgz \
      && tar -xzf /tmp/wp.tgz -C /usr/local/bin wireproxy && chmod +x /usr/local/bin/wireproxy; \
    curl -fsSL "https://github.com/ViRb3/wgcf/releases/download/v2.3.1/wgcf_2.3.1_linux_${WP}" -o /usr/local/bin/wgcf \
      && chmod +x /usr/local/bin/wgcf; \
    git clone --quiet --depth 1 https://github.com/monoxgas/sRDI /opt/srdi \
      && rm -rf /opt/srdi/.git; \
    # The repo ships C sources but no encoder bins. Build both bitnesses with mingw
    # and extract .text; then materialise the encoder instead of vendoring blobs.
    cd /opt/srdi && mkdir -p bin \
      && x86_64-w64-mingw32-gcc -shared -Os -s -o /tmp/s64.dll ShellcodeRDI/ShellcodeRDI.c 2>/dev/null \
      && x86_64-w64-mingw32-objcopy -O binary --only-section=.text /tmp/s64.dll bin/ShellcodeRDI_x64.bin \
      && i686-w64-mingw32-gcc -shared -Os -s -o /tmp/s32.dll ShellcodeRDI/ShellcodeRDI.c 2>/dev/null \
      && i686-w64-mingw32-objcopy -O binary --only-section=.text /tmp/s32.dll bin/ShellcodeRDI_x86.bin \
      && python3 lib/Python/EncodeBlobs.py /opt/srdi >/dev/null \
      && cd /; \
    git clone --quiet --depth 1 https://github.com/TheWover/donut /opt/donut \
      && make -C /opt/donut -f Makefile.mono donut >/dev/null 2>&1 || make -C /opt/donut >/dev/null 2>&1 || true; \
    find /opt/donut -maxdepth 2 -name donut -type f -exec install -m 0755 {} /usr/local/bin/donut \; ; \
    rm -rf /opt/donut/.git /tmp/*.tgz /tmp/*.gz /tmp/oob.zip /tmp/oobs.zip /tmp/s64.dll /tmp/s32.dll
# Offensive gap-fill: binary analysis, secret scanning, mobile, AD, cloud and
# protocol tooling the hunt skills already name. Release binaries are pinned and
# architecture-guarded; apt already supplied checksec/binwalk/apktool/gdb/
# smbclient/ldap-utils/wine and the Android SDK.
ARG CAPA_VERSION=v10.0.0
ARG FLOSS_VERSION=v3.2.0
ARG GITLEAKS_VERSION=v8.30.1
ARG TRUFFLEHOG_VERSION=v3.99.7
ARG JADX_VERSION=v1.5.6
ARG ENUM4LINUX_NG_COMMIT=a0924d3c5dab113095602017d74383c5221967d7
ARG KUBEBENCH_VERSION=v0.16.0
ARG TRIVY_VERSION=v0.76.1
ARG CLOUDFOX_VERSION=v2.0.5
ARG AMASS_VERSION=v5.1.3
ARG WEBSOCAT_VERSION=v1.14.1
ARG GRPCURL_VERSION=v1.9.4
ARG RADARE2_VERSION=6.2.4
ARG GCLOUD_VERSION=550.0.0
ARG KUBECTL_VERSION=v1.37.2
ARG DOCKER_VERSION=28.5.2
ARG EXPLOITDB_COMMIT=f08907b131f851c2ec3c052906f82ca83703ebef
ARG SHARPCOLLECTION_COMMIT=9f68b4bd33a41653764ba6547e7a7bd9e4bcec84
ARG PEASS_TAG=20261101-1d836ae9
RUN set -eux; \
    case "$TARGETARCH" in \
      amd64) GO_ARCH=amd64; X64_ARCH=x86_64; GL_ARCH=x64; GCLOUD_ARCH=x86_64; TRIVY_ARCH=Linux-64bit; CAPA_ARCH= ;; \
      arm64) GO_ARCH=arm64; X64_ARCH=aarch64; GL_ARCH=arm64; GCLOUD_ARCH=arm; TRIVY_ARCH=Linux-ARM64; CAPA_ARCH=-arm64 ;; \
      *) echo "unsupported arch: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    fetch_zip() { url="$1"; name="$2"; shift 2; \
      curl -fsSL "$url" -o /tmp/t.zip; \
      unzip -o -q /tmp/t.zip -d /tmp/td; \
      find /tmp/td -type f -name "$name" -exec install -m 0755 {} /usr/local/bin/ \; ; \
      rm -rf /tmp/t.zip /tmp/td; }; \
    fetch_tar() { url="$1"; name="$2"; \
      curl -fsSL "$url" -o /tmp/t.tgz; \
      mkdir -p /tmp/td && tar -xzf /tmp/t.tgz -C /tmp/td; \
      find /tmp/td -type f -name "$name" -exec install -m 0755 {} /usr/local/bin/ \; ; \
      rm -rf /tmp/t.tgz /tmp/td; }; \
    git_pin() { repo="$1"; dir="$2"; commit="$3"; \
      mkdir -p "$dir" \
      && git -C "$dir" init -q \
      && git -C "$dir" remote add origin "$repo" \
      && (git -C "$dir" fetch --quiet --depth 1 origin "$commit" \
          || git -C "$dir" fetch --quiet --filter=blob:none origin \
          || git -C "$dir" fetch --quiet origin) \
      && git -C "$dir" checkout -q "$commit" \
      && rm -rf "$dir/.git"; }; \
    # capa's Linux PyInstaller build needs glibc 2.38, bookworm has 2.36: use the
    # Python distribution in a venv. floss' binary still runs on bookworm.
    python3 -m venv /opt/capa; \
    /opt/capa/bin/pip install --no-cache-dir "flare-capa==${CAPA_VERSION#v}" \
      && ln -s /opt/capa/bin/capa /usr/local/bin/capa; \
    if [ "$GO_ARCH" = amd64 ]; then \
      fetch_zip "https://github.com/mandiant/flare-floss/releases/download/${FLOSS_VERSION}/floss-${FLOSS_VERSION}-linux.zip" floss; \
    else \
      python3 -m venv /opt/floss; \
      /opt/floss/bin/pip install --no-cache-dir "flare-floss==${FLOSS_VERSION#v}" \
        && ln -s /opt/floss/bin/floss /usr/local/bin/floss; \
    fi; \
    fetch_tar "https://github.com/gitleaks/gitleaks/releases/download/${GITLEAKS_VERSION}/gitleaks_${GITLEAKS_VERSION#v}_linux_${GL_ARCH}.tar.gz" gitleaks; \
    fetch_tar "https://github.com/trufflesecurity/trufflehog/releases/download/${TRUFFLEHOG_VERSION}/trufflehog_${TRUFFLEHOG_VERSION#v}_linux_${GO_ARCH}.tar.gz" trufflehog; \
    curl -fsSL "https://github.com/skylot/jadx/releases/download/${JADX_VERSION}/jadx-${JADX_VERSION#v}.zip" -o /tmp/jadx.zip; \
    mkdir -p /opt/jadx && unzip -o -q /tmp/jadx.zip -d /opt/jadx && chmod +x /opt/jadx/bin/jadx; \
    ln -s /opt/jadx/bin/jadx /usr/local/bin/jadx; \
    git_pin https://github.com/CiscoCXSecurity/enum4linux-ng /opt/enum4linux-ng "$ENUM4LINUX_NG_COMMIT"; \
    pip install --no-cache-dir -r /opt/enum4linux-ng/requirements.txt \
      && ln -s /opt/enum4linux-ng/enum4linux-ng.py /usr/local/bin/enum4linux-ng \
      && chmod +x /usr/local/bin/enum4linux-ng; \
    fetch_tar "https://github.com/aquasecurity/kube-bench/releases/download/${KUBEBENCH_VERSION}/kube-bench_${KUBEBENCH_VERSION#v}_linux_${GO_ARCH}.tar.gz" kube-bench; \
    fetch_tar "https://github.com/aquasecurity/trivy/releases/download/${TRIVY_VERSION}/trivy_${TRIVY_VERSION#v}_${TRIVY_ARCH}.tar.gz" trivy; \
    fetch_zip "https://github.com/BishopFox/cloudfox/releases/download/${CLOUDFOX_VERSION}/cloudfox-linux-${GO_ARCH}.zip" cloudfox; \
    fetch_tar "https://github.com/owasp-amass/amass/releases/download/${AMASS_VERSION}/amass_linux_${GO_ARCH}.tar.gz" amass; \
    curl -fsSL "https://github.com/vi/websocat/releases/download/${WEBSOCAT_VERSION}/websocat.${X64_ARCH}-unknown-linux-musl" -o /usr/local/bin/websocat \
      && chmod +x /usr/local/bin/websocat; \
    curl -fsSL "https://github.com/fullstorydev/grpcurl/releases/download/${GRPCURL_VERSION}/grpcurl_${GRPCURL_VERSION#v}_linux_${GO_ARCH}.deb" -o /tmp/grpcurl.deb \
      && dpkg-deb -x /tmp/grpcurl.deb / \
      && chmod +x /usr/bin/grpcurl; \
    curl -fsSL "https://github.com/radareorg/radare2/releases/download/${RADARE2_VERSION}/radare2_${RADARE2_VERSION}_${GO_ARCH}.deb" -o /tmp/r2.deb \
      && dpkg-deb -x /tmp/r2.deb / \
      && ldconfig \
      && ln -s /usr/bin/radare2 /usr/local/bin/rizin; \
    curl -fsSL "https://dl.google.com/dl/cloudsdk/channels/rapid/downloads/google-cloud-cli-${GCLOUD_VERSION}-linux-${GCLOUD_ARCH}.tar.gz" -o /tmp/gcloud.tgz \
      && mkdir -p /opt/google-cloud-sdk && tar -xzf /tmp/gcloud.tgz -C /opt/google-cloud-sdk --strip-components=1 \
      && ln -s /opt/google-cloud-sdk/bin/gcloud /opt/google-cloud-sdk/bin/gsutil /opt/google-cloud-sdk/bin/bq /usr/local/bin/; \
    curl -fsSL "https://dl.k8s.io/release/${KUBECTL_VERSION}/bin/linux/${GO_ARCH}/kubectl" -o /usr/local/bin/kubectl \
      && chmod +x /usr/local/bin/kubectl; \
    curl -fsSL "https://download.docker.com/linux/static/stable/${X64_ARCH}/docker-${DOCKER_VERSION}.tgz" -o /tmp/docker.tgz \
      && mkdir -p /tmp/docker && tar -xzf /tmp/docker.tgz -C /tmp/docker \
      && install -m 0755 /tmp/docker/docker/docker /usr/local/bin/docker; \
    git_pin https://gitlab.com/exploit-database/exploitdb.git /opt/exploitdb "$EXPLOITDB_COMMIT"; \
    ln -s /opt/exploitdb/searchsploit /usr/local/bin/searchsploit; \
    mkdir -p /opt/windows-tools; \
    curl -fsSL "https://github.com/peass-ng/PEASS-ng/releases/download/${PEASS_TAG}/winPEASx64.exe" -o /opt/windows-tools/winPEASx64.exe; \
    for f in Rubeus.exe SharpHound.exe Seatbelt.exe; do \
      curl -fsSL "https://raw.githubusercontent.com/Flangvik/SharpCollection/${SHARPCOLLECTION_COMMIT}/NetFramework_4.7_x64/$f" -o "/opt/windows-tools/$f"; \
    done; \
    chmod +x /opt/windows-tools/*.exe; \
    find /usr/bin /opt/jadx/bin /opt/google-cloud-sdk/bin /opt/exploitdb -type f -exec chmod +x {} +; \
    rm -rf /tmp/*.tgz /tmp/*.zip /tmp/*.deb /tmp/td /tmp/docker; \
    checksec --file=/bin/ls >/dev/null; apktool --version >/dev/null; jadx --version >/dev/null; \
    capa --version >/dev/null; gitleaks version >/dev/null; trufflehog --version >/dev/null; \
    enum4linux-ng --help >/dev/null; kube-bench --help >/dev/null; trivy --version >/dev/null; \
    cloudfox --help >/dev/null; amass -version >/dev/null; websocat --version >/dev/null; \
    grpcurl --version >/dev/null; radare2 -v >/dev/null; gcloud --version >/dev/null; \
    kubectl version --client >/dev/null; docker --version >/dev/null; wine --version >/dev/null; \
    searchsploit --help >/dev/null 2>&1 || true; adb version >/dev/null; apksigner --version >/dev/null; \
    zipalign -h >/dev/null 2>&1 || true
# The shim sits ahead of curl on PATH and gives every call a sticky per-host
# browser identity plus proxy pinning.
COPY deploy/opsec/opsec-curl /usr/local/opsec/bin/curl
COPY deploy/opsec/opsec-check /usr/local/opsec/bin/opsec-check
COPY deploy/opsec/opsec-bash /usr/local/opsec/bin/bash
COPY deploy/opsec/opsec-c2 /usr/local/opsec/bin/opsec-c2
COPY deploy/opsec/opsec-preflight /usr/local/opsec/bin/opsec-preflight
COPY deploy/opsec/opsec-pool-refresh /usr/local/opsec/bin/opsec-pool-refresh
COPY deploy/opsec/opsec-warp /usr/local/opsec/bin/opsec-warp
COPY deploy/opsec/opsec-oob /usr/local/opsec/bin/opsec-oob
RUN chmod +x /usr/local/opsec/bin/*
ENV PATH=/usr/local/opsec/bin:$PATH
ENV PYTHONSAFEPATH=1
# Fail closed on public egress until a proxy pool is configured (System settings).
ENV OPSEC_STRICT=1
COPY tools/ /app/tools/
COPY --from=sliver /sliver-client /usr/local/bin/sliver-client
COPY --from=executor-relay /kudeta-egress-relay /usr/local/bin/kudeta-egress-relay
COPY --from=executor-relay /kudeta-files /usr/local/bin/kudeta-files
COPY --from=executor-relay /kudeta-mcp-server /usr/local/bin/kudeta-mcp-server
COPY deploy/c2/sliver.sh deploy/c2/mythic.sh /usr/local/bin/
COPY skills/ /app/skills/
# arsenal: fixed, JSON-emitting tool chains with profiles + rate limiting + an
# optional scope contract. The tool reads KUDETA_DATA_DIR for its artifact tree.
COPY deploy/arsenal/arsenal.py /usr/local/bin/arsenal
RUN chmod +x /usr/local/bin/arsenal /usr/local/bin/sliver-client /usr/local/bin/sliver.sh /usr/local/bin/mythic.sh \
    && ln -sf /usr/local/libexec/kudeta-httpx /usr/local/bin/httpx \
    && httpx -version
# Verify single deduplicated Chromium runtime installed earlier in /opt/kudeta-browser.
RUN test -x /opt/kudeta-browser/chrome && command -v certutil >/dev/null
# Copy pre-built binary and supervisor entrypoint last so Go rebuilds reuse cached tool layers.
COPY dist/${TARGETARCH}/kudeta /app/kudeta
COPY start.sh /app/start.sh
RUN chmod +x /app/kudeta /app/start.sh
# Persist evidence, workspaces and secret.key; JWT signing stays outside data/.
VOLUME ["/app/data"]
EXPOSE 8787 8788
ENTRYPOINT ["/app/start.sh"]
CMD ["-addr", ":8787", "-proxy", ":8788"]
