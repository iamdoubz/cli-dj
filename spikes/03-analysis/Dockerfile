# Spike 03: analysis candidates. Essentia (BPM, beats, key, loudness) + aubio (BPM/beats) + ffmpeg (silence).
FROM python:3.11-slim
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg aubio-tools && rm -rf /var/lib/apt/lists/*
RUN pip install --no-cache-dir essentia numpy
COPY analyze.py judge.py /
ENTRYPOINT ["python", "/analyze.py"]
