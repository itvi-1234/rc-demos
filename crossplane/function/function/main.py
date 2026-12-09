"""Command line entry point. It starts the gRPC server that Crossplane calls."""

import click
from crossplane.function import logging, runtime

from function import fn


@click.command()
@click.option(
    "--debug",
    "-d",
    is_flag=True,
    help="Emit debug logs.",
)
@click.option(
    "--address",
    default="0.0.0.0:9443",
    show_default=True,
    help="Address at which to listen for gRPC connections.",
)
@click.option(
    "--tls-certs-dir",
    help="Serve using mTLS certificates from this directory.",
    envvar="TLS_SERVER_CERTS_DIR",
)
@click.option(
    "--insecure",
    is_flag=True,
    help="Run without mTLS credentials. If you supply this flag --tls-certs-dir is ignored.",
)
def cli(debug: bool, address: str, tls_certs_dir: str, insecure: bool) -> None:  # noqa: FBT001
    """Run the Runtime Conditions composition function."""
    level = logging.Level.DEBUG if debug else logging.Level.INFO
    logging.configure(level=level)
    try:
        runtime.serve(
            fn.FunctionRunner(),
            address,
            creds=runtime.load_credentials(tls_certs_dir),
            insecure=insecure,
        )
    except Exception as exc:
        # Exit with an error code so Kubernetes restarts the pod.
        raise click.ClickException(f"cannot run function: {exc}") from exc


if __name__ == "__main__":
    cli()
