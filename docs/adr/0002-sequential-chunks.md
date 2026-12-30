# Upload chunks sequentially

Chunks of an Upload arrive strictly in order and are streamed to disk, so the only state needed to resume is how much of the content has arrived. We rejected parallel chunks, which can be faster on high-latency connections, because they need per-chunk bookkeeping and reassembly. With files of about 2 GB, simple and reliable resuming is worth more than peak speed.
