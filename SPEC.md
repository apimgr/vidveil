# Project Overrides

## App reset

app_reset: true
reset_cutoff: 202701010808
set_by: specification

## CSRF

The project follows AI.md PART 11 for CSRF binding: the HMAC covers the nonce and the current owner-token cookie value. The token is not bound to an IP address or a user account. This project has token owners and no user accounts; this rule resolves the conflicting “Bound to” row in PART 16.
