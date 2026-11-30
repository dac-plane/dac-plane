-- +goose Up
-- 00023: an environment resource can be observed in a Failed state.
--
-- Additive to the allowed states: version 22 keeps serving. "failed" reports a
-- resource that terminated before it reached readiness (image startup failure,
-- exec-server exit, or an expired activeDeadlineSeconds). It lets a failed
-- provisioning converge the Attempt instead of waiting for readiness forever.

ALTER TABLE environment_observation DROP CONSTRAINT environment_observation_state_check;
ALTER TABLE environment_observation ADD CONSTRAINT environment_observation_state_check
  CHECK (state IN ('absent', 'starting', 'running', 'hibernated', 'unknown', 'failed'));

-- +goose Down
ALTER TABLE environment_observation DROP CONSTRAINT environment_observation_state_check;
ALTER TABLE environment_observation ADD CONSTRAINT environment_observation_state_check
  CHECK (state IN ('absent', 'starting', 'running', 'hibernated', 'unknown'));