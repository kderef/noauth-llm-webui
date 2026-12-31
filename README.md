# Simple LLM Interface
> A simple LLM web interface like ChatGPT, but without all the hassle

## Techical Details
- Run a web server on 0.0.0.0:6969
- Serve a simple chatGPT-style AI interface with inline markdown, thinking options, file uploading, think block support
- Query the openAI compatible endpoint at http://localhost:8000/v1 with api key REMOVED_API_KEY 
- No login or authentication
- Store conversations for individual users by identifying their client in some way

### Project goals
- [x] Reachable within my network through port 6969
- [x] Web interface with a chat bar, model selection, thinking menu, and file uploading
- [x] Query the Radiance OpenAI API endpoint at http://localhost:8000/v1
- [x] Inline markdown, code block, and think block support
- [x] Mobile browser support
