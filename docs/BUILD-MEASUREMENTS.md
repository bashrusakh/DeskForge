# Build measurements

Docker image build timings and sizes for the Rust release profile, measured
once on 2026-12-15 to decide whether thin LTO should replace fat LTO. The
numbers are a single-run record, not a benchmark; see [Limits](#limits).

Measurement date: 2026-12-15 · Environment: Linux amd64, Docker 29.10.1,
8 cores, 31 GB RAM.
Command: `docker buildx build --load --platform linux/amd64`, build context =
repository root, Dockerfile [`docker/Dockerfile`](../docker/Dockerfile), the
`SOURCE_DATE_EPOCH` build arg set.

## Profiles compared

- **Fat LTO (current, kept)** – `[profile.release]` in
  [`server/Cargo.toml`](../server/Cargo.toml): `lto = true`,
  `codegen-units = 1`, `panic = "abort"`, `strip = true`.
- **Thin LTO (experiment)** – the same profile with only `lto = "thin"`.

## Results

| Metric | Fat LTO | Thin LTO | Delta |
| --- | --- | --- | --- |
| Wall clock, whole build | 429 s | 346 s | −19.3% |
| Rust cook (dependency compilation) | 268.7 s | 249.8 s | −18.9 s |
| Final Rust build + link (`hbbs`, `hbbr`, `rustdesk-utils`) | 134.3 s | 73.1 s | −61.2 s |
| Rust critical path | 403.0 s | 322.9 s | −19.9% |
| Image size | 135,948,442 B | 136,895,083 B | +0.70% |
| `hbbs` | 7,133,688 B | 7,543,544 B | +5.74% |
| `hbbr` | 3,504,616 B | 3,758,824 B | +7.25% |
| `rustdesk-utils` | 763,480 B | 812,736 B | +6.45% |
| `apimain` (Go) | 45,735,936 B | unchanged | 0 |

Deltas are computed from the two runs, percentages relative to the fat run; the
Rust critical path is cook + final build/link (403.0 s fat, 322.9 s thin).

## Decision

Rule: keep thin LTO only if binary growth is under 3% and the time saved is
over 20%.

- Growth: `hbbs` +5.74%, `hbbr` +7.25%, `rustdesk-utils` +6.45% (image +0.70%) – over 3%.
- Time: −19.3% wall, −19.9% Rust critical path – under 20%.

Both criteria fail, so the experiment was reverted and `lto = true` kept;
the release profile in `server/Cargo.toml` is unchanged.

## Smoke test

`docker/scripts/ci-smoke-test.sh amd64 deskforge:fat` exited 0 on the fat-LTO
image: healthy container, `/admin/` redirected, port 21114 not on loopback.

## Prior state

- The sqlx dummy-DB creation was removed from the Dockerfile and CI earlier on
  this branch (`dd6bf40`, "ci: remove sqlx dummy-DB build steps"), so builds no
  longer need a dummy database.
- PR #284 ("stream Go Docker cache exports as tar archives", `2d785fc`) was
  merged upstream into `main` after this branch's base (`acca779`); it is
  unrelated to these measurements.

## Interpretation

### Facts

- Wall clock is dominated by Rust: the Rust critical path is 93.9% of the fat
  wall time (403.0 / 429) and 93.3% of the thin one (322.9 / 346).
- Almost all of thin's saving is in the final build + link (61.2 s of the 83 s
  wall saving); dependency cook saved only 18.9 s.
- Thin grew every Rust binary by 5.7–7.3%. Those binaries total about 11.4 MB
  against a ~136 MB image (45.7 MB of it `apimain`), consistent with the image
  moving only +0.70%.

### Hypothesis (not established)

- The saving is a best case for a warm dependency cache: with colder cook, thin
  would account for a smaller share of wall time. Not tested.

### Cache conditions

- BuildKit registry/GitHub Actions cache was warm for the base images in both
  runs.
- Rust compile steps ran fully in both runs: a profile change invalidates
  Cargo fingerprints, so the thin run was a full rebuild, not fat artifact reuse.

### Limits

- One run per profile; no repeats, so run-to-run noise is unknown.
- Shared machine: other load may have influenced both timings.
- amd64 only; no arm64 measurement.
- Local build only: no CI wall time was measured in this environment.
