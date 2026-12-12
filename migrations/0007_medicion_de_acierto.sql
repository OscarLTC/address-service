-- Mediciones de acierto contra el GPS de entrega (internal/accuracy). Solo cifras
-- agregadas por distrito: ninguna dirección ni coordenada de clientes.

CREATE TABLE IF NOT EXISTS accuracy_runs (
    id                bigserial PRIMARY KEY,
    created_at        timestamptz NOT NULL DEFAULT now(),
    created_by        text NOT NULL,
    snapshot_version  text NOT NULL,
    method            text NOT NULL,   -- cv5: validación cruzada en 5 pliegues
    truth             text NOT NULL,   -- dataset de verdad usado
    rows_measured     integer NOT NULL,
    auto              integer NOT NULL,
    auto_ok           integer NOT NULL,
    aa                integer NOT NULL,
    aa_ok             integer NOT NULL,
    review            integer NOT NULL
);

CREATE TABLE IF NOT EXISTS accuracy_districts (
    run_id         bigint NOT NULL REFERENCES accuracy_runs(id) ON DELETE CASCADE,
    ubigeo_code    char(6) NOT NULL,
    rows_measured  integer NOT NULL,
    auto           integer NOT NULL,
    auto_ok        integer NOT NULL,
    aa             integer NOT NULL,
    aa_ok          integer NOT NULL,
    review         integer NOT NULL,
    PRIMARY KEY (run_id, ubigeo_code)
);
