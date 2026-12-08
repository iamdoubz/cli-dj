# clidj analyzer worker: Python + Essentia + ffmpeg. Shares /data (clidj.db) and the read-only music mount with clidj.
FROM python:3.11-slim
RUN apt-get update && apt-get install -y --no-install-recommends ffmpeg tzdata && rm -rf /var/lib/apt/lists/*
RUN pip install --no-cache-dir essentia numpy
COPY clidj_analyzer.py /usr/local/bin/
RUN groupadd -r -g 101 analyzer && useradd -r -u 100 -g 101 analyzer && mkdir /data && chown analyzer /data && chmod 1777 /data  # any uid: see PUID/PGID
USER analyzer
ENTRYPOINT ["python", "-u", "/usr/local/bin/clidj_analyzer.py"]
CMD ["/data/clidj.db"]
