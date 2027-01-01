-- Reviews that nothing owns the chat of, or whose worker has ended, whatever became
-- of their reviewer, while a turn in it is still open.
-- name: ListReleasedReviewsWithOpenTurns :many
SELECT review.id FROM review
WHERE (review.controller_generation = ''
       OR review.session_id IN (SELECT sessions.id FROM sessions WHERE sessions.is_terminated = 1))
  AND review.id IN (
      SELECT conversation_turns.handled_by_review_id FROM conversation_turns
      WHERE conversation_turns.state IN ('queued', 'running')
        AND conversation_turns.handled_by_review_id IS NOT NULL
  )
ORDER BY review.id;
