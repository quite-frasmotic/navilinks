FROM python:3.12-slim
WORKDIR /app
RUN pip install --no-cache-dir "spotapi>=2.1,<3"
COPY resolver.py .
RUN useradd -r -u 1000 app
USER app
EXPOSE 8000
HEALTHCHECK --interval=30s --timeout=3s CMD python -c "import urllib.request as u; u.urlopen('http://127.0.0.1:8000/healthz', timeout=2)" || exit 1
CMD ["python", "resolver.py"]
