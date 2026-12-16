# The extractor of delivered files (platform delivered-files design v2 section 2.5): python 3.12-slim and a pinned pypdf, nothing else.
# No pycryptodome (an encrypted PDF is refused, never opened), no officecli, no reportlab. The fixed command is
#   python -I -B /usr/local/bin/filecheck <sha256> /in/f.<ext>
# It is not a language of sandbox_run: only the sandbox service starts it, in a fresh container with no network, a read-only input
# and no log (docker LogConfig none; on Kubernetes the pod is deleted once its output is read).
ARG BASE=ghcr.io/idp-xyz/mirror:public.ecr.aws__docker__library__python__3.12-slim
FROM ${BASE}
RUN --mount=type=bind,source=wheels,target=/wheels \
    pip install --no-index --no-deps --no-cache-dir --disable-pip-version-check --root-user-action=ignore /wheels/*.whl && pip check
COPY filecheck /usr/local/bin/filecheck
USER 65534:65534
WORKDIR /tmp
ENV HOME=/tmp LANG=C.UTF-8 PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
# no ENTRYPOINT and no CMD: the service gives the whole command (python -I -B /usr/local/bin/filecheck SHA /in/f.EXT)
