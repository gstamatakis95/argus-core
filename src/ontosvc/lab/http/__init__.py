"""The lab router: every HTTP route the workbench UI calls, as thin handlers over `Service`.

It holds no deployment concerns. `create_app` builds the lab server (`ontosvc lab`, bound to localhost); the platform
mounts the same app inside its production app and adds auth, sessions, limits and telemetry around it.
"""
from __future__ import annotations

from .app import create_app

__all__ = ["create_app"]
