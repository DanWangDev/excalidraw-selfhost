# Security Hardening

This repository can be deployed safely for personal self-hosted use, but the stock sample configuration is not production-safe without additional hardening.

This document defines the hardened deployment baseline for an internet-accessible instance served through Cloudflare Tunnel with local SQLite storage, GitHub OAuth, authenticated real-time collaboration, and anonymous read-only shared links.

## Deployment Model

- Public ingress goes through Cloudflare Tunnel only.
- The Go origin service binds locally and is not exposed directly on a public interface.
- SQLite is the default persistence layer for canvases and shared documents.
- GitHub OAuth remains the primary browser login flow.
- Real-time collaboration remains enabled, but requires an authenticated session.
- The OpenAI proxy is disabled by default and is mounted only when explicitly enabled.

## Sharing Policy

- `GET /api/v2/{id}` remains public for read-only shared document access.
- `POST /api/v2/post/` requires authentication.
- Private canvas APIs and collaboration endpoints require authentication.

## Required Environment Variables

Set these values for a hardened deployment:

```env
APP_ALLOWED_ORIGINS=https://draw.example.com
GITHUB_CLIENT_ID=your_github_client_id
GITHUB_CLIENT_SECRET=your_github_client_secret
GITHUB_REDIRECT_URL=https://draw.example.com/auth/callback
JWT_SECRET=generate_at_least_32_random_bytes
STORAGE_TYPE=sqlite
DATA_SOURCE_NAME=/root/excalidraw.db
ENABLE_OPENAI_PROXY=false
ALLOW_BEARER_AUTH=false
SESSION_COOKIE_NAME=excalidraw_session
```

Optional values:

```env
OPENAI_API_KEY=
OPENAI_BASE_URL=https://api.openai.com
DEX_ALLOWED_ORIGIN=https://draw.example.com
CONTENT_SECURITY_POLICY=default-src 'self'; connect-src 'self' https: wss:; img-src 'self' data: blob: https:; style-src 'self' 'unsafe-inline'; script-src 'self' 'unsafe-inline' 'unsafe-eval'; worker-src 'self' blob:; font-src 'self' data:; frame-ancestors 'none'; base-uri 'self'; form-action 'self'; object-src 'none'
```

## Secure Defaults

- `JWT_SECRET` is mandatory and must be strong.
- Session auth uses an `HttpOnly` cookie instead of redirecting a JWT through the URL.
- Bearer-token auth is disabled by default.
- HTTP CORS and `/socket.io/` origin checks are driven by `APP_ALLOWED_ORIGINS`.
- Security headers and server timeouts are enabled.
- Request bodies for shared documents, canvas saves, and OpenAI proxy calls are size-limited.

## Cloudflare Posture

- Route the public hostname to the local origin through Cloudflare Tunnel.
- Do not publish port `3002` directly to the public internet.
- Enforce HTTPS at the edge.
- Consider Cloudflare rate limiting or WAF rules on:
  - `/auth/login`
  - `/auth/callback`
  - `GET /api/v2/{id}`
- If you want another layer in front of the app, put Cloudflare Access in front of the authenticated routes.

## Source Build Requirement

Use a local source build for deployment instead of an unreviewed upstream image tag. The compose files in this repo are set up to build from `excalidraw-complete.Dockerfile`.

## Hardening Checklist

- Add repo-owned security documentation and keep deployment examples aligned with it.
- Fail fast when `JWT_SECRET` is missing or weak.
- Require OAuth state validation for GitHub and OIDC callbacks.
- Set secure session and OAuth cookies with `Path=/`, `HttpOnly`, `SameSite=Lax`, and `Secure` on HTTPS.
- Replace `/?token=...` redirects with cookie-based browser sessions.
- Allow anonymous shared-document reads only; require auth for shared-document creation.
- Disable the OpenAI proxy by default and mount it only when explicitly enabled.
- Restrict HTTP CORS and `/socket.io/` requests to `APP_ALLOWED_ORIGINS`.
- Require authentication for private canvas APIs and collaboration traffic.
- Validate socket event payloads and room identifiers before use.
- Add request-size limits, security headers, and HTTP server timeouts.
- Bind local services behind Cloudflare Tunnel instead of exposing public ports.

## Verification Checklist

- GitHub OAuth succeeds with a valid `state` value and fails when `state` is missing or mismatched.
- No JWT appears in browser redirect URLs, history, or access logs.
- Anonymous `GET /api/v2/{id}` works for an existing shared document.
- Anonymous `POST /api/v2/post/` is rejected.
- Authenticated canvas CRUD still works with the session cookie.
- Users connecting from the allowed app origin can collaborate in real time.
- Disallowed origins cannot reach the API or establish socket connections.
- SQLite data persists across restarts.
