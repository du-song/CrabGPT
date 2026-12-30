"""Accept CrabGPT's whisper-cli arguments and transcribe a WAV from stdin."""
import argparse
import io
import os
import sys
import wave
from pathlib import Path

RATE = 16000
MAX_SAMPLES = RATE * 180


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("-m", type=Path, required=True)
    parser.add_argument("-t", type=int, choices=range(1, 17), required=True)
    parser.add_argument("-l", choices=["auto"], default="auto")
    parser.add_argument("-nt", action="store_true")
    parser.add_argument("-np", action="store_true")
    parser.add_argument("-of", choices=["/dev/null"])
    parser.add_argument("-f", choices=["-"], required=True)
    args = parser.parse_args()

    # Restrict only this worker, including threads created by native libraries.
    cpus = sorted(os.sched_getaffinity(0))[-args.t:]
    os.sched_setaffinity(0, cpus)
    os.nice(5)
    os.environ["OPENBLAS_NUM_THREADS"] = "1"
    os.environ["OMP_NUM_THREADS"] = str(len(cpus))

    data = sys.stdin.buffer.read(2 * MAX_SAMPLES + 65536)
    with wave.open(io.BytesIO(data), "rb") as source:
        if (source.getframerate(), source.getnchannels(), source.getsampwidth()) != (RATE, 1, 2):
            return 1
        pcm = source.readframes(MAX_SAMPLES + 1)
    if not pcm or len(pcm) > 2 * MAX_SAMPLES or len(pcm) % 2 or not any(pcm):
        return 1

    # Import after applying the CPU limits.
    import numpy as np
    import sherpa_onnx

    samples = np.frombuffer(pcm, dtype="<i2").astype("float32") / 32768
    recognizer = sherpa_onnx.OfflineRecognizer.from_sense_voice(
        model=str(args.m),
        tokens=str(args.m.with_name("tokens.txt")),
        language=args.l,
        use_itn=True,
        num_threads=len(cpus),
        provider="cpu",
    )
    text = []
    start = 0
    while start < len(samples):
        end = len(samples)
        if end - start > 16 * RATE:
            # Split at the quietest 200 ms between 10 and 15 seconds.
            begin = start + 10 * RATE
            frames = samples[begin:start + 15 * RATE].reshape(-1, 320)
            power = np.mean(frames ** 2, axis=1)
            quiet = np.argmin(np.convolve(power, np.ones(10), mode="valid"))
            end = begin + (int(quiet) + 5) * 320
        stream = recognizer.create_stream()
        stream.accept_waveform(RATE, samples[start:end])
        recognizer.decode_stream(stream)
        segment = stream.result.text.strip()
        if segment:
            text.append(segment)
        start = end
    if not text:
        return 1
    sys.stdout.buffer.write(("\n".join(text) + "\n").encode("utf-8"))
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except (EOFError, wave.Error, OSError, ValueError, RuntimeError):
        sys.exit(1)
