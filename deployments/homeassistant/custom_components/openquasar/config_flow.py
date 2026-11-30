"""Add an OpenQuasar server via Home Assistant's integration UI."""

import voluptuous as vol
from aiohttp import ClientError, ClientResponseError
from homeassistant import config_entries
from homeassistant.helpers.aiohttp_client import async_get_clientsession
from homeassistant.helpers.selector import TextSelector, TextSelectorConfig, TextSelectorType

from .api import OpenQuasarAPI, normalize_url

FORM = vol.Schema({
    vol.Required("url"): str,
    vol.Required("token"): TextSelector(TextSelectorConfig(type=TextSelectorType.PASSWORD)),
})


class OpenQuasarFlow(config_entries.ConfigFlow, domain="openquasar"):
    VERSION = 1

    async def async_step_user(self, user_input=None):
        errors = {}
        if user_input is not None:
            try:
                url = normalize_url(user_input["url"])
                token = user_input["token"].strip()
                if not token:
                    raise ValueError("missing token")
                api = OpenQuasarAPI(async_get_clientsession(self.hass), url, token)
                await api.snapshot()
            except ClientResponseError as exc:
                errors["base"] = "invalid_auth" if exc.status in (401, 403) else "cannot_connect"
            except (ClientError, TimeoutError, ValueError):
                errors["base"] = "cannot_connect"
            else:
                await self.async_set_unique_id(url)
                self._abort_if_unique_id_configured()
                return self.async_create_entry(title=url, data={"url": url, "token": token})
        return self.async_show_form(step_id="user", data_schema=FORM, errors=errors)
