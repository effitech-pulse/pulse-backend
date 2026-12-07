# syntax=docker/dockerfile:1
ARG ML_BASE_IMAGE
FROM ${ML_BASE_IMAGE}
USER root
RUN pip install --no-deps setuptools==80.9.0 wheel==0.45.1
RUN rm -rf /packages/model /packages/contracts /packages/ml
COPY --from=model pyproject.toml /packages/model/pyproject.toml
COPY --from=model esp /packages/model/esp
COPY --from=model scripts /packages/model/scripts
COPY --from=contracts pyproject.toml /packages/contracts/pyproject.toml
COPY --from=contracts gen/python /packages/contracts/gen/python
COPY pyproject.toml /packages/ml/pyproject.toml
COPY pulse_ml /packages/ml/pulse_ml
COPY runtime-constraints.txt /packages/runtime-constraints.txt
RUN pip install -c /packages/runtime-constraints.txt opentelemetry-exporter-otlp-proto-grpc==1.38.0 opentelemetry-exporter-otlp-proto-common==1.38.0 opentelemetry-proto==1.38.0 && \
    pip uninstall -y effitech-ml-service effitech-pulse-contracts effitech-esp-model && \
    pip install --no-deps --no-build-isolation /packages/model /packages/contracts /packages/ml && pip check
WORKDIR /app
CMD ["python","-m","pulse_ml.server"]
