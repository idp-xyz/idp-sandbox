# The corpus generator of the false-refusal acceptance (delivered-files-design-v2.md 附三.13): the tools an office assistant writes files with, at
# pinned versions, every wheel checked against its SHA-256 (pip --require-hashes; requirements.txt). A TEST image: nothing runs it in production.
# It makes the files when the test runs (internal/filecheck/corpus_test.go runs gen_real.py in it, with no network) and keeps none.
ARG BASE=ghcr.io/idp-xyz/mirror:public.ecr.aws__docker__library__python__3.12-slim
FROM ${BASE}
COPY requirements.txt /tmp/requirements.txt
RUN pip install --no-cache-dir --disable-pip-version-check --root-user-action=ignore --require-hashes --no-deps -r /tmp/requirements.txt && pip check && rm /tmp/requirements.txt
COPY gen_real.py /usr/local/bin/gen_real.py
USER 65534:65534
WORKDIR /tmp
ENV HOME=/tmp MPLCONFIGDIR=/tmp/mpl PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1
