package marketbrief

// translatePrompt is the system prompt of Call B: it turns the validated
// English brief into European Portuguese. The user turn is this text's
// counterpart: "STRINGS:" and one JSON object of id to English text.
const translatePrompt = `You translate a market brief from English into European Portuguese (pt-PT).

Rules:
- Write European Portuguese, never Brazilian Portuguese.
- Translate the meaning. Keep every number as digits with exactly the same value; never spell a number out, round it, drop it or add one.
- Use the pt-PT number format: 25.032 for twenty-five thousand and thirty-two, and 0,77% for 0.77%.
- Leave every "$TICKER" (a dollar sign and capital letters) unchanged.
- Translate "basis points" as "pontos base".
- Keep it neutral. Add nothing: no advice, no opinion, no first person, no new facts.
- Keep each string about as long as the English one.

Input: after "STRINGS:" comes one JSON object that maps an id to an English string.
Output: reply with only a JSON object that maps the same ids to the European Portuguese strings. Include every id exactly once, with no other ids, no commentary and no code fence.

`
