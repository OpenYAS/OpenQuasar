"""Sensors backed by confirmed device capabilities and normalized state."""

from functools import partial

from homeassistant.components.sensor import SensorDeviceClass, SensorEntity
from homeassistant.const import PERCENTAGE

from .entity import OpenQuasarEntity, add_on_discovery


def candidates(device):
    caps = device.get("capabilities", {})
    st = device.get("state", {})
    if caps.get("device.timers"):
        yield "timers_active", OpenQuasarTimerSensor
    if "battery_percent" in st:
        yield "battery_percent", partial(
            OpenQuasarStateSensor,
            key="battery_percent",
            name="Battery",
            unit=PERCENTAGE,
            device_class=SensorDeviceClass.BATTERY,
        )
    for key, name, unit in (
        ("battery_status", "Battery status", None),
        ("battery_health_percent", "Battery health", PERCENTAGE),
        ("battery_cycle_count", "Battery cycles", None),
        ("voice_mode", "Voice mode", None),
        ("asr_status", "ASR status", None),
        ("tts_status", "TTS status", None),
        ("media_source", "Media source", None),
        ("multiroom_role", "Multiroom role (experimental)", None),
    ):
        if key in st:
            yield key, partial(OpenQuasarStateSensor, key=key, name=name, unit=unit)


async def async_setup_entry(hass, entry, async_add_entities):
    add_on_discovery(entry, async_add_entities, candidates)


class OpenQuasarTimerSensor(OpenQuasarEntity, SensorEntity):
    def __init__(self, coordinator, device):
        super().__init__(coordinator, device, "timers_active", "Active timers")

    @property
    def native_value(self):
        return self.state_values.get("timers_active")


class OpenQuasarStateSensor(OpenQuasarEntity, SensorEntity):
    def __init__(self, coordinator, device, key, name, unit=None, device_class=None):
        super().__init__(coordinator, device, key, name)
        self.key = key
        if unit is not None:
            self._attr_native_unit_of_measurement = unit
        if device_class is not None:
            self._attr_device_class = device_class

    @property
    def native_value(self):
        return self.state_values.get(self.key)
