class PCM16CaptureProcessor extends AudioWorkletProcessor {
  constructor() {
    super();
    this.targetRate = 16000;
    this.chunkSamples = 640; // 40ms at 16kHz
    this.outBuf = new Int16Array(this.chunkSamples);
    this.outIdx = 0;
    this.fracPos = 0;
    this.lastSample = 0;
    this.muted = false;

    this.port.onmessage = (e) => {
      if (e.data && typeof e.data.muted === 'boolean') {
        this.muted = e.data.muted;
      }
    };
  }

  process(inputs) {
    const input = inputs[0];
    if (!input || input.length === 0 || !input[0]) {
      return true;
    }
    const ch0 = input[0];
    if (this.muted) {
      return true;
    }

    const step = sampleRate / this.targetRate;
    let sumSq = 0;
    let count = 0;

    while (this.fracPos < ch0.length) {
      const idx = Math.floor(this.fracPos);
      const frac = this.fracPos - idx;
      const s0 = idx === 0 ? this.lastSample : ch0[idx - 1];
      const s1 = ch0[idx];
      const val = s0 + (s1 - s0) * frac;
      const clamped = Math.max(-1, Math.min(1, val));

      this.outBuf[this.outIdx++] = clamped < 0 ? clamped * 0x8000 : clamped * 0x7fff;
      sumSq += clamped * clamped;
      count++;

      if (this.outIdx >= this.chunkSamples) {
        const rms = Math.sqrt(sumSq / Math.max(1, count));
        const copy = this.outBuf.slice();
        this.port.postMessage({ pcm: copy.buffer, rms }, [copy.buffer]);
        this.outIdx = 0;
        sumSq = 0;
        count = 0;
      }
      this.fracPos += step;
    }

    this.lastSample = ch0[ch0.length - 1];
    this.fracPos -= ch0.length;
    return true;
  }
}

registerProcessor('pcm16-capture', PCM16CaptureProcessor);
