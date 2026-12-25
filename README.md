# twux

![twux](assets/twux-icon-150.png)


Restreaming of Twitch live streams to VK. 

## Usage

Access is limited to VK IDs listed in `ALLOWED_VK_USERS`. 

1. Start a stream on Twitch and open twux via `https://vk.ru/app<app_id>`.
2. Choose a Twitch stream and the VK community you want to restream it to.
3. Press  **Start**.

## VK mini-app setup

1. Create a mini-app at [dev.vk.ru](https://dev.vk.ru) and copy its ID and protected key into `VK_MINIAPP_ID`
   and `VK_MINIAPP_SECRET`.
2. Set the public HTTPS URL of twux (for example, `https://your.domain.example/`) as the URL for Mobile App and
   Mobile Web in the mini-app placement settings (or as its development URL).
3. Set `ALLOWED_VK_USERS` to the VK IDs that may use twux.


## Configuration

Configuration is done via environment variables.

| Variable               | Default value | Description                                                                                                                           |
| ---------------------- | ------------- | ------------------------------------------------------------------------------------------------------------------------------------- |
| `DB_FILEPATH`          | –             | **_Required._** Path to SQLite database file. Inside the Docker container `DB_FILEPATH` is already set to `/data/twux.db` by default. |
| `ALLOWED_VK_USERS`     | –             | **_Required._** Comma-separated VK user IDs allowed to open twux, e.g. `123456789,987654321` (no spaces around commas).               |
| `VK_MINIAPP_SECRET`    | –             | **_Required._** Protected key of the VK mini-app from `dev.vk.ru`.                                                                    |
| `VK_MINIAPP_ID`        | `54994709`    | _Optional._ VK mini-app ID. Must match the mini-app whose key is set in `VK_MINIAPP_SECRET`.                                          |
| `HTTP_ADDR`            | `:8080`       | _Optional._ Listen address.                                                                                                           |
| `TWITCH_CHANNELS`      | –             | _Optional._ Comma-separated Twitch channel names pre-filled in the channel selector. Any channel name can still be entered manually.  |
| `VK_SCOPE`             | `video,wall`  | _Optional._ VK permissions requested via VK Bridge. `wall` is required for wall posts.                                                |
| `VK_API_VERSION`       | `5.131`       | _Optional._ VK API version used for VK Bridge calls.                                                                                  |
| `STREAM_QUALITY`       | `best`        | _Optional._ Streamlink quality selector.                                                                                              |
| `STREAMLINK_BIN`       | `streamlink`  | _Optional._ Streamlink binary name or path.                                                                                           |
| `FFMPEG_BIN`           | `ffmpeg`      | _Optional._ FFmpeg binary name or path.                                                                                               |
| `RESTREAM_MAX_RETRIES` | `5`           | _Optional._ Number of pipeline retries after a failure.                                                                               |
| `RESTREAM_BACKOFF_MIN` | `5s`          | _Optional._ Initial backoff between pipeline retries.                                                                                 |
| `RESTREAM_BACKOFF_MAX` | `60s`         | _Optional._ Maximum backoff between pipeline retries.                                                                                 |

## Development

1. Copy `.env.example` to `.env.dev` and set `ALLOWED_VK_USERS` to your VK ID, plus `VK_MINIAPP_ID` and
   `VK_MINIAPP_SECRET`.
2. Run `make dev` (loads `.env.dev` and runs `go run ./cmd/twux`).
3. Set a public HTTPS URL pointing to your local server as the development URL of the mini-app and open
   `https://vk.ru/app<app_id>`.

Other targets:

- `make test` — run unit tests.
- `make test-race` — run tests with the race detector.

## License

[MIT](LICENSE)

## Author

Oleg Fomin [@ofstudio](https://t.me/ofstudio)
