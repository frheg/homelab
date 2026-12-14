# LLM engines on kratos, December 2026

Qwen4-35B-A3B on the RTX 5060 Ti 16 GB, i5-14400F, 31 GB DDR5, measured 2026-12-07. It chose the engine for
`qwen4-35b` (Basalt) and the settings in `platform/llm/models/qwen4-35b*.yaml`.

## Method

- One engine at a time in Docker on the host, GPU reserved (`gpuctl reserve`), nothing else heavy running, 25 GB memory
  cap as the llm pod has.
- Short: three 400-token stories, reasoning off. Image: one picture described. Depth: a synthetic log with a code at 40%
  of its length, filled to 32k, 64k, 110k, 232k, 450k or 900k tokens, then "state the code, write a 300-word story"
  (400 tokens), so generation is measured with the context full. The code was found in every answer that came.
- Generation and prompt reading from the stream (time to the first token, then tokens per second), the same for every
  engine; llama.cpp's own timings agree.

## First: the PCIe link

The card had trained at PCIe 5.0 **x1** since at least 2026-11-07 (kernel: "limited by 32.0 GT/s PCIe x1 link"). The
card was not fully seated at its far end; reseated, it runs at x8 (252 Gb/s). Prompt reading doubled, and llama.cpp's
expert cache went from 55-66 to 71-79 tok/s. Check after any hardware change:
`cat /sys/bus/pci/devices/0000:01:00.0/current_link_width` (8).

## Results (tok/s)

| Engine / setup | Short | Image | 32k | 110k | 232k | 450k | Prompt reading |
|---|---|---|---|---|---|---|---|
| Basalt v0.7.1, NVFP4 pack, int8 KV, 256k | 135-139 | 144 | 138 | 129 | 123 | - | 8,000-9,400 |
| **Basalt v0.7.1, 512k (qwen4-35b)** | 125-127 | 178 | 130 | 122 | 126 | 77 | 8,000-9,400; 2,750 at 450k |
| Basalt v0.7.1, 1M | 124-130 | 156 | 131 | 118 | 113 | 59 | 1,170 at 450k; a 900k prompt does not fit its KV pool |
| Strata 0.2.27 on the UD-IQ4_XS GGUF, 128k | 119-124 | 139 | - | 113.5 | - | - | 3,750 |
| Strata Compact pack (lower quality), 256k | 97-101 | none | - | 91.5 | 75.9 | - | 1,800-2,000 |
| **Ora 2.6bpw GGUF, llama.cpp master 307ffd8, all on the GPU, q8_0 KV, 128k (qwen4-35b-ora)** | 103-105 | 107 | 93 | 84 | - | - | 2,500-2,700 |
| llama.cpp master 307ffd8, q8_0 KV, 7 GiB expert cache, 256k (the old fallback) | 61-79 | 64-66 | 70 | 66 | 58 | - | 880-1,025 |
| llama.cpp b12974, f16 KV, 7-8.5 GiB expert cache, 128k | 75-81 | 63-66 | - | 64-66 | - | - | 930-1,870 |
| Strata Balanced pack, 128k/256k | 42-51 | none | - | 34.6 | 26.1 | - | 545-734 |
| Before (llama.cpp b12974, q4_0 KV, n-cpu-moe 25, 512k) | 50-54 | 49-53 | - | - | 7.5 | - | ~850 |

## What we learned

- **Basalt** (fused per-model CUDA kernels, NVFP4 weights the card computes natively, MTP and DFlash 2 drafting) is
  about twice llama.cpp's best and stays almost flat with depth. 512k costs next to nothing against 256k below 232k.
- **llama.cpp, quantized KV**: qwen4exp's sparse attention ran dense over the whole cache with a quantized KV
  (issue 33776), so generation fell with depth (7.5 tok/s at 232k with q4_0). f16 KV, or q8_0 since PR 33682 (merged
  2026-12-07), fixes it: 58-66 tok/s deep.
- **llama.cpp, things that did not help**: MTP drafting (±1 tok/s, 40-55% acceptance), the n-gram table in RAM
  (`--lazy-mode off`, 10% slower: it pushes expert pages out of the RAM the pod may use), pinning to P-cores (it already
  uses 6 threads), `--load-mode none` (faster prompt reading only without the expert cache, which is slower overall),
  an expert cache above 7 GiB (+1-2 tok/s), `--moe-cache-cpu-share 0.2` (-5%). `--ubatch-size 2048` doubles prompt
  reading where it fits (128k with f16 KV).
- **Strata**: its own packs run on a simpler engine without drafting or image reading in 0.2.27; on Unsloth's GGUF its
  main engine is fast, but only for the exact files whose sha256 it pins, and it plans from the host's RAM. Removed.
- **Power**: the GPU draws ~70 W of 180 at batch 1 with clocks at their maximum; it waits on small kernels, not on
  power, so a higher limit gains nothing.
- **RAM is the limit** for the longest contexts: Basalt at 1M and Strata need more than the pod's 25 GB next to the
  cluster.
- **Basalt takes the host's free RAM**: it sizes its RAM expert tier from the whole machine's free RAM less 2 GiB, not
  from the pod's limit. Unbounded it held 21-23 GiB and, beside an image build, ran kratos out of memory (2026-12-07
  23:59, the kernel killed it and k3s restarted). `--resident-budget-gib 8` holds 8 GiB of experts in RAM and reads the
  rest from the pack: 12.6 GiB peak at full speed. 4 GiB: 9.1 GiB, 6-35% slower. `--max-running 4` (default 64 slots)
  saves about 1.5 GiB more.
- **After a swap** from a llama.cpp model back to Basalt, the first answer or two run at ~85 tok/s, then 125-135 again.

## Ora 2.6bpw (2026-12-14)

`oracomputing/Qwen4-35B-A3B-Ora-GGUF` 2.6bpw: 11.9 GB of weights fit the card with no expert offload (14.4 GiB VRAM at
128k). Short 103-105 tok/s, image 107; 400-token answers at 32k/64k/110k deep 93/89/84; prompt reading 2,500-2,700
tok/s; the code was found every time. Loading the n-gram table into RAM (`--lazy-mode off`) changed nothing; MTP
drafting was slower on short answers (93-100) and costs 1.2 GiB. 256k and `--ubatch-size 2048` did not start (VRAM).
It replaced the IQ4_XS fallback (61-79 short, 58 at 232k) as `qwen4-35b-ora`; Basalt stays about 25% faster on short
answers and 45% at 110k deep. Quality is Ora's claim (97.9% of the original), not measured here.

## Swift and Gemma 4 (2026-12-14), tried and not kept

Both run on Basalt v0.7.1 (Gemma needed an image built with `BASALT_MODELS="qwen4exp;gemma4"`), GPU reserved, same method.

| Setup | Short | Image | 24-32k | 49-64k | 87-110k | 184-232k | 450k |
|---|---|---|---|---|---|---|---|
| Swift-Qwen4-35B-A3B NVFP4 (ukisai, a fine-tune for shorter reasoning), 512k, int8 KV | 124-133 | 149 | 129 | 122 | 125 | 98 | 48 |
| Qwen4-35B-A3B NVFP4 stock (qwen4-35b), 512k | 125-127 | 178 | 130 | - | 122 | 126 | 77 |
| Gemma 4 26B-A4B NVFP4-F8 (jesdga/Gemma-4-Basalt), 256k, fp8 KV | 125-133 | 140 | 85 | 70 | 51 | 32 | - |

Gemma's depths are fewer tokens for the same text (tokenizer). Prompt reading: Gemma 5,000 tok/s at 24k and 1,360 at
184k; Swift 4,200-8,600. Answer length over six general prompts at the default effort (completion tokens): Swift 8,644,
stock 9,434, Gemma 7,910; all answers checked were right. Swift's claimed 50% fewer thinking tokens is for agentic
coding benchmarks and did not show here (8% fewer). Swift ties stock to 110k and is slower deeper; Gemma starts level
and falls off fast with depth. Neither was added as a model.
