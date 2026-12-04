# Compose Secrets

This directory holds local secret material for the local Compose stack.

Rules:

- Files without a `.example` suffix are git-ignored and should contain your local secret material.
- `*.example` files are tracked templates with placeholder values.
- Run `make compose-secrets-init` from the repo root to create missing local secret files from the
  templates.
- Edit the local files, not the `*.example` templates.
- The generic tracked templates are:
  - `q15_postgres_password.example`
  - `moonshot_api_key.example`
  - `ollama_api_key.example`
  - `zai_api_key.example`
  - `deepinfra_api_key.example`
  - `brave_api_key.example`
  - `gemini_api_key.example`
  - `q15_telegram_token.example`
  - `q15_telegram_allowed_user_ids.example`
  - `github_token.example`
