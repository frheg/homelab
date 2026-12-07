# The GPU gateway image (platform/llm): llama-swap with two engines it starts per model.
#   Basalt (/opt/basalt, `basalt serve`): Qwen4-35B-A3B, NVIDIA Blackwell only. Its image is the base: the CUDA 13.4
#     runtime, its engine and its Python server in a venv. Built from its own Dockerfile (see README).
#   llama.cpp (/app/llama-server): every other model, and the Qwen4 fallback. Built from its own
#     .devops/cuda.Dockerfile for the same CUDA 13.4, so both engines share one runtime (see README).
# llama-swap comes from the upstream image, the same layout as upstream's Containerfile.
ARG BASALT=basalt:v0.7.1-qwen4exp
ARG LLAMA=llama-cpp-server-cuda:307ffd8-cuda13
ARG SWAP=ghcr.io/mostlygeek/llama-swap:v275-cuda-b12602
FROM ${SWAP} AS swap
FROM ${LLAMA} AS llama

FROM ${BASALT}
# llama.cpp's runtime needs libgomp beside what the CUDA runtime base has
RUN apt-get update \
    && apt-get install -y --no-install-recommends libgomp1 \
    && rm -rf /var/lib/apt/lists/*
COPY --from=llama /app /app
COPY --from=swap /app/llama-swap /app/llama-swap
ENV PATH="/app:/opt/basalt/bin:${PATH}"
WORKDIR /app
ENTRYPOINT ["/app/llama-swap"]
