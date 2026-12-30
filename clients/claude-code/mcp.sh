claude mcp add-json --scope user chronomem '{
  "type": "http",
  "url": "https://mem.exemplo.com/mcp",
  "headersHelper": "chronomem auth-headers --agent claude-code"
}'
