#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
VENV_DIR="${SCRIPT_DIR}/.import-venv"
PYTHON_BIN="${VENV_DIR}/bin/python"
PIP_BIN="${VENV_DIR}/bin/pip"

cd "${SCRIPT_DIR}"

if [[ ! -d "${VENV_DIR}" ]]; then
  echo "Creating virtualenv at ${VENV_DIR}"
  python3 -m venv "${VENV_DIR}"
fi

if [[ ! -x "${PYTHON_BIN}" ]]; then
  echo "Virtualenv python not found at ${PYTHON_BIN}" >&2
  exit 1
fi

echo "Installing import-only Python requirements into ${VENV_DIR}"
"${PIP_BIN}" install -r import_requirements.txt

echo "Importing Omega clean browse artifacts"
"${PYTHON_BIN}" import_omega_clean_to_db.py

echo "Importing UltraGCN clean browse artifacts"
"${PYTHON_BIN}" import_ultragcn_clean_to_db.py

echo "Browse artifact import complete."
