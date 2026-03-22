load-test:
	@./scripts/test-integration.sh \
		--start-time "2025-01-01T00:00:00Z" \
		--end-time "2025-01-31T00:00:00Z" \
		--min-interval "2m" \
		--max-interval "4h" \
		--seed 42

