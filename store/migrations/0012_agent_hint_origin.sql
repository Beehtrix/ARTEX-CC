-- add_hint stamped every hint "human" whatever its caller, and the web UI
-- records its own as "web-ui", so a stored "human" hint came from an agent.
UPDATE exploration_nodes SET origin = 'agent' WHERE kind = 'hint' AND origin = 'human';
