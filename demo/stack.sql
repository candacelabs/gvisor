-- A complete program and its state live in PostgreSQL.
CREATE TABLE program (
    pc integer PRIMARY KEY,
    opcode text NOT NULL,
    argument integer
);

INSERT INTO program VALUES
    (0, 'PUSH', :'input'::integer),
    (1, 'CALL', 3),   -- add_two
    (2, 'HALT', NULL),
    (3, 'PUSH', 2),   -- add_two:
    (4, 'ADD',  NULL),
    (5, 'RET',  NULL);

CREATE TABLE machine (
    id integer PRIMARY KEY,
    pc integer NOT NULL REFERENCES program,
    halted boolean NOT NULL DEFAULT false
);

CREATE TABLE data_stack (
    machine_id integer REFERENCES machine,
    depth integer,
    value integer NOT NULL,
    PRIMARY KEY (machine_id, depth)
);

CREATE TABLE return_stack (
    machine_id integer REFERENCES machine,
    depth integer,
    return_pc integer NOT NULL REFERENCES program,
    PRIMARY KEY (machine_id, depth)
);

CREATE PROCEDURE step(vm_id integer) LANGUAGE plpgsql AS $$
DECLARE
    current_pc integer;
    next_pc integer;
    stopped boolean;
    op text;
    arg integer;
    top_depth integer;
    right_value integer;
BEGIN
    SELECT m.pc, m.halted, p.opcode, p.argument
      INTO STRICT current_pc, stopped, op, arg
      FROM machine m JOIN program p ON p.pc = m.pc
      WHERE m.id = vm_id
      FOR UPDATE OF m;

    IF stopped THEN
        RAISE EXCEPTION 'machine % has halted', vm_id;
    END IF;
    next_pc := current_pc + 1;

    CASE op
        WHEN 'PUSH' THEN
            INSERT INTO data_stack
            SELECT vm_id, coalesce(max(depth) + 1, 0), arg
            FROM data_stack WHERE machine_id = vm_id;
        WHEN 'CALL' THEN
            INSERT INTO return_stack
            SELECT vm_id, coalesce(max(depth) + 1, 0), next_pc
            FROM return_stack WHERE machine_id = vm_id;
            next_pc := arg;
        WHEN 'ADD' THEN
            DELETE FROM data_stack
            WHERE machine_id = vm_id
              AND depth = (SELECT max(depth) FROM data_stack WHERE machine_id = vm_id)
            RETURNING depth, value INTO STRICT top_depth, right_value;
            UPDATE data_stack SET value = value + right_value
            WHERE machine_id = vm_id AND depth = top_depth - 1;
            IF NOT FOUND THEN
                RAISE EXCEPTION 'ADD needs two operands';
            END IF;
        WHEN 'RET' THEN
            DELETE FROM return_stack
            WHERE machine_id = vm_id
              AND depth = (SELECT max(depth) FROM return_stack WHERE machine_id = vm_id)
            RETURNING return_pc INTO STRICT next_pc;
        WHEN 'HALT' THEN
            next_pc := current_pc;
    END CASE;

    UPDATE machine SET pc = next_pc, halted = (op = 'HALT') WHERE id = vm_id;
END
$$;

CREATE VIEW vm_state AS
SELECT m.id, pg_backend_pid() AS backend_pid, m.pc, p.opcode, m.halted,
       ARRAY(SELECT value FROM data_stack WHERE machine_id = m.id ORDER BY depth) AS data,
       ARRAY(SELECT return_pc FROM return_stack WHERE machine_id = m.id ORDER BY depth) AS returns
FROM machine m JOIN program p ON p.pc = m.pc;
