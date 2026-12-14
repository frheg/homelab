# llama-swap

The GPU gateway image (`platform/llm`): llama-swap with two engines, started per model by its `cmd`.

- **Basalt** (`basalt serve`, github.com/jesdga95/basalt): Qwen4-35B-A3B in NVFP4, about 125 to 139 tok/s and almost
  flat up to 232k tokens deep on the RTX 5060 Ti, prompt reading about 9,000 tok/s (measured 2026-12-07,
  docs/llm-benchmarks-2026-12.md). Blackwell (sm_120) only. Its image is the base of this one.
- **llama.cpp** (`llama-server`): every other model, and `qwen4-35b-ora`, the fallback for Qwen4 (Ora 2.6bpw GGUF, all on the GPU).

Current: llama-swap v275, Basalt v0.7.1 (only the `qwen4exp` engine), llama.cpp master 307ffd8 (2026-12-07, has
PR 33682: sparse attention for a q8_0 KV cache, needed by qwen4exp), all on CUDA 13.4.3, built 2026-12-07.

Language: Dockerfile only; each engine is built by its own upstream Dockerfile.

New image (each engine first, then this file; nvcc at -j16 can run out of RAM, so -j8):

    # Basalt
    git clone --depth 1 --branch v<N> https://github.com/jesdga95/basalt /tmp/basalt
    sed -i 's/-j"$(nproc)"/-j8/' /tmp/basalt/Dockerfile
    docker build --build-arg BASALT_MODELS=qwen4exp -t basalt:v<N>-qwen4exp /tmp/basalt

    # llama.cpp, for the same CUDA as Basalt
    git clone --depth 1 https://github.com/ggml-org/llama.cpp /tmp/llama.cpp     # or --branch b<N>
    sed -i 's/-j$(nproc)/-j8/' /tmp/llama.cpp/.devops/cuda.Dockerfile
    docker build -f /tmp/llama.cpp/.devops/cuda.Dockerfile --target server --build-arg CUDA_VERSION=13.4.3 \
        --build-arg CUDA_DOCKER_ARCH=120 -t llama-cpp-server-cuda:<commit>-cuda13 /tmp/llama.cpp

    # this image
    docker build --build-arg BASALT=basalt:v<N>-qwen4exp --build-arg LLAMA=llama-cpp-server-cuda:<commit>-cuda13 \
        -t kratos:5000/llama-swap:v275-basalt<N>-<commit> services/llama-swap
    skopeo --insecure-policy copy --dest-tls-verify=false docker-daemon:kratos:5000/llama-swap:<tag> docker://kratos:5000/llama-swap:<tag>
    skopeo inspect --tls-verify=false --format '{{.Digest}}' docker://kratos:5000/llama-swap:<tag>

then pin the digest in `platform/llm/llm.yaml` and `platform/llm/llm-confidential.yaml`. Before that, check that every
flag in `platform/llm/models/*.yaml` is still in `llama-server --help` or `basalt serve --help`, and start the default
model once. Keep the CUDA version of the two engines the same.
