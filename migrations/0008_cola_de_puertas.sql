-- Cola de puertas de GPS: anclas de GPS de entrega que la numeración de su calle no
-- confirma (cmd/snapshotbuild -gps-coherencia -cola-puertas). Un operador mira cada
-- una en el mapa y la confirma o la rechaza. La decisión no crea un ancla: el
-- snapshot siguiente la aplica a la fila de GPS de esa puerta (internal/snapbuild).
--
-- Guarda puntos de entrega con calle y número, sin el texto de la dirección ni datos
-- del cliente. No hay llave foránea a streets (ver 0006).
CREATE TABLE IF NOT EXISTS door_reviews (
    id            bigserial PRIMARY KEY,
    door_key      text NOT NULL,           -- ubigeo|tipo|clave de la calle|número
    ubigeo_code   char(6) NOT NULL,
    street_id     bigint NOT NULL,
    street_name   text NOT NULL,
    house_number  integer NOT NULL CHECK (house_number BETWEEN 1 AND 99999),
    location      geometry(Point, 4326) NOT NULL,
    kind          text NOT NULL,           -- plata | candidata | nombre_parecido
    gps_id        text NOT NULL DEFAULT '',
    dist_street   real NOT NULL DEFAULT 0, -- metros del punto a su calle
    status        text NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'confirmed', 'rejected', 'unsure')),
    note          text NOT NULL DEFAULT '',
    created_by    text NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    decided_by    text,
    decided_at    timestamptz
);
-- Una sola fila abierta por puerta; las decididas quedan como historial.
CREATE UNIQUE INDEX IF NOT EXISTS door_reviews_open_key ON door_reviews (door_key) WHERE status = 'open';
CREATE INDEX IF NOT EXISTS door_reviews_key_idx ON door_reviews (door_key);
CREATE INDEX IF NOT EXISTS door_reviews_queue_idx ON door_reviews (status, ubigeo_code, street_id);
