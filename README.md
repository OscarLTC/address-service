# Address Intelligence Service (Lima)

Servicio para normalizar y resolver direcciones peruanas. Este repositorio es el **arranque desde cero**: hoy contiene la Fase 1 del plan (normalizador determinístico + endpoint `/v1/normalize`) y la guía para conseguir los datos que faltan.

- Plan completo: [`docs/plan.md`](docs/plan.md)
- Qué necesitas y en qué orden: [`docs/SETUP.md`](docs/SETUP.md)
- Decisiones de arquitectura: [`docs/adr/`](docs/adr/)

## Inicio rápido

Requiere Go 1.22 o superior. No hay dependencias externas.

```bash
make test     # 98 casos de normalización + idempotencia + catálogo + geometría
make bench    # latencia del normalizador
make run      # servidor en :8080
make catalog  # regenera data/catalog/ubigeos.json desde el Excel del INEI
make osm      # descarga de OpenStreetMap límites, puntos addr:* y calles de Lima y Callao (data/osm, no versionado)
make golden   # genera data/geo/districts.json y goldenset/golden_v1.csv (no sobrescribe el test congelado)
make eval     # evalúa el normalizador sobre el dataset de oro (falla si G1 en test < 95 %)
```

```bash
curl -s localhost:8080/v1/normalize \
  -d '{"address":"Clle. Los Sáuces #245, Ate, Lima, Lima"}'
```

Devuelve el texto normalizado, los componentes (vía, nombre, número, Mz/Lt, urbanización...), la ubicación detectada (con su ubigeo y fuente), `match_key`, `phonetic_key` y una lista de `flags` con todo lo que fue ambiguo o se aplicó con cautela.

La ubicación (distrito, provincia, departamento) puede venir en campos separados, concatenada en `address` o mezclada; también se acepta `ubigeo`.

## Estructura

```text
cmd/resolver/            servidor HTTP (hoy: /healthz y /v1/normalize)
cmd/catalogbuild/        genera el catálogo desde el Excel de ubigeos del INEI
cmd/osmfetch/            descarga datos crudos de OpenStreetMap (API Overpass)
cmd/goldengen/           genera límites distritales y el dataset de oro desde OSM
cmd/goldeneval/          evalúa el normalizador contra el dataset de oro
cmd/sampleprofile/       perfila una muestra real (data/private) con el normalizador; su salida no se versiona
private/            consulta de la muestra privada, planilla de etiquetado e importador al dataset de oro
internal/txt/            utilidades de texto (tildes, claves, fonética simple)
internal/catalog/        catálogo de ubigeos y búsqueda por nombre
internal/normalizer/     pipeline de normalización y detección de ubicación
internal/geo/            polígonos, punto en polígono y límites distritales
internal/golden/         formato CSV del dataset de oro
data/catalog/            ubigeos.json (INEI 2022, 1891 distritos, generado) y ubigeos_seed.json (alias y zonas de Lima/Callao)
data/geo/districts.json  límites de los 50 distritos de Lima y Callao (OSM, ODbL, generado)
data/rules/lexicon.json  diccionarios de reglas
data/config/zones.json   zonas de cobertura activas
testdata/                casos de prueba del normalizador (formato independiente del lenguaje)
goldenset/               dataset de oro (ver goldenset/README.md)
docs/                    plan, guía de arranque y ADRs
```

## Cómo trabajar

1. Encuentras una dirección que se normaliza mal.
2. La agregas como caso en `testdata/normalize_cases.json` (hoy falla).
3. Ajustas `data/rules/lexicon.json` o el código hasta que pase.
4. Si cambió el comportamiento, subes `Version` en `internal/normalizer/normalizer.go`.

## Estado

- Hecho: normalización (limpieza, tokenización, abreviaturas por posición, parseo de vía/número/Mz/Lt/interior/urbanización/referencia), detección de departamento/provincia/distrito con precedencias y ambigüedades, cobertura por zona, `/v1/normalize`.
- Hecho: límites distritales de Lima y Callao desde OSM; dataset de oro de calles (`golden_v1.csv`, 2,463 filas) y de Mz/Lt con urbanizaciones y AA.HH. reales de OSM (`golden_mzlt_v1.csv`, 1,014 filas), con test congelado; evaluador. Con `normalizer/0.7.0` la métrica G1 da 99.2 % en test, con 0 ubigeos equivocados y 100 % de idempotencia. **No es la exactitud real**: el ruido es sintético (ver `goldenset/README.md`).
- Hecho: primera muestra real de una operación (600 direcciones, en `data/private/`, no versionada). Con los campos de ubicación, el ubigeo coincide con el del sistema de origen en el 99.3 %. Hallazgos en `las notas privadas de la muestra`.
- Hecho: 200 direcciones reales etiquetadas por un LLM (etiquetas "plata", sin revisión humana). Sobre ellas, G1 da 68.1 % en dev y 58.7 % en test, con 0 ubigeos equivocados. Esa es la brecha real frente al 99 % del sintético.
- Falta (siguiente): revisión humana de las etiquetas plata (al menos las filas donde el LLM corrigió al normalizador), decidir la convención del interior sin marcador, campos `number` y `reference` en `/v1/normalize`, ingesta de calles al modelo de datos (Fase 2), snapshot en RAM, `/v1/geocode`, admin con mapa.
- Catálogo: nacional (INEI 2022, 1891 distritos). Falta el distrito 1892, creado después; se agrega en `ubigeos_seed.json` y se corre `make catalog`. Solo `LIMA_METRO` está activa en `data/config/zones.json`.
- Nombres repetidos en el país (Miraflores, San Miguel, Surco...): si exactamente uno cae en una zona activa se elige ese, con el flag `DISTRICT_BY_ACTIVE_ZONE`. Activar más zonas puede volver ambiguos nombres que hoy se resuelven.
