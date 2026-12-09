# The Runtime Conditions composition function.
#
#   docker build -t rc-demos/function-runtime-conditions:dev crossplane/function
FROM python:3.12-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PYTHONPATH=/app

WORKDIR /app

COPY requirements.txt /app/requirements.txt
RUN pip install --no-cache-dir -r /app/requirements.txt

COPY function /app/function

# Crossplane runs the function as user 2000. Nothing in /app needs to be written.
USER 2000:2000
EXPOSE 9443
ENTRYPOINT ["python", "-m", "function.main"]
