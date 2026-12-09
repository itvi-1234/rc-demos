# The Runtime Conditions composition function.
#
# Build from the repository root, because the image also needs the Kratix
# resolver:
#
#   docker build -f crossplane/function/Dockerfile -t rc-demos/function-runtime-conditions:dev .
FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PYTHONPATH=/app

WORKDIR /app

COPY crossplane/function/requirements.txt /app/requirements.txt
RUN pip install --no-cache-dir -r /app/requirements.txt

# The same Profile checks the Kratix demo runs, used here as a library.
COPY kratix/promises/application-release/pipeline/resolver.py /app/resolver.py
COPY crossplane/function/function /app/function

# Crossplane runs the function as user 2000. Nothing in /app needs to be written.
USER 2000:2000
EXPOSE 9443
ENTRYPOINT ["python", "-m", "function.main"]
