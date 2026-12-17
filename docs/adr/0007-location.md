# ADR-0007: Respect explicit Antigravity location denials

- **Status:** Accepted
- **Date:** 2026-12-17

## Context

A paid account can report full quota alongside an unsupported location.

## Decision

Recognize explicit location reasons (scoped to the active tier or when no allowed tiers exist) and known location denial messages. Clear cached plan and quota and evict cached entries for affected rows. Allow automatic failover in rotate and live switch while keeping manual selection available. Generic 403 errors retain their existing handling.

## Consequences

Each refresh reevaluates eligibility. No new credential state is stored. Message-only denials in unfamiliar languages may go undetected.

## Confirmation

Usage tests cover structured responses and generic permission errors. CLI tests exercise selection and table layout.
