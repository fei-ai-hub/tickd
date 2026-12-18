#!/usr/bin/env python3
"""Minimal fixture entrypoint for UI E2E tests."""
import json

if __name__ == "__main__":
    print(json.dumps({"status": "success", "message": "ok"}))
