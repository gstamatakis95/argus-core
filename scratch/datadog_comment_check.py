"""Throwaway file: checks that Datadog Code Security comments on pull requests. This PR is closed unmerged."""
import subprocess


def run(cmd: str) -> None:
    """Runs a shell command (deliberately unsafe so the analyzer flags it)."""
    subprocess.call(cmd, shell=True)
    eval(cmd)
