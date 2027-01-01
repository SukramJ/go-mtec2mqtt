#!/usr/bin/with-contenv bashio
# SPDX-License-Identifier: MIT
# Copyright (C) 2026 The go-mtec2mqtt Authors.
# Home Assistant add-on entrypoint for go-mtec2mqtt.
#
# Reads the user's add-on options (/data/options.json) via bashio, maps them
# onto the daemon's MTEC_* environment variables, wires up Ingress, and
# finally exec's the binary so it becomes PID 1 and receives signals directly.
# The daemon ships no config file in the add-on image — every setting is
# supplied through MTEC_* env here (main.go falls back to env-only when no
# config.yaml is found).
#
# Every `bashio::config` read is assigned to a plain variable BEFORE it is
# exported. `export VAR="$(cmd)"` in one step discards the exit status of
# the command substitution (SC2155) — a failing bashio call would silently
# produce an empty value instead of aborting the script. Splitting the
# assignment from the export lets `set -e` see and act on the failure.
set -euo pipefail

bashio::log.info "Starting go-mtec2mqtt add-on..."

# --- Modbus (M-TEC inverter / espressif gateway) ---
MTEC_MODBUS_IP="$(bashio::config 'modbus_ip')"
MTEC_MODBUS_PORT="$(bashio::config 'modbus_port')"
MTEC_MODBUS_SLAVE="$(bashio::config 'modbus_slave')"
MTEC_MODBUS_TIMEOUT="$(bashio::config 'modbus_timeout')"
export MTEC_MODBUS_IP MTEC_MODBUS_PORT MTEC_MODBUS_SLAVE MTEC_MODBUS_TIMEOUT

# --- MQTT ---
# Zero-config: when mqtt_server is left empty, borrow the broker the
# Supervisor already knows about (the HA MQTT integration / core-mosquitto
# add-on) via the mqtt service. An explicit mqtt_server always wins.
# Until the service is offered the add-on waits.
if bashio::config.has_value 'mqtt_server'; then
  MTEC_MQTT_SERVER="$(bashio::config 'mqtt_server')"
  MTEC_MQTT_PORT="$(bashio::config 'mqtt_port')"
  MTEC_MQTT_LOGIN="$(bashio::config 'mqtt_login')"
  MTEC_MQTT_PASSWORD="$(bashio::config 'mqtt_password')"
  export MTEC_MQTT_SERVER MTEC_MQTT_PORT MTEC_MQTT_LOGIN MTEC_MQTT_PASSWORD
else
  # After a power cut this add-on can start before the broker's.
  waited=0
  until bashio::services.available 'mqtt'; do
    if [ $((waited % 60)) -eq 0 ]; then
      bashio::log.warning "mqtt_server is empty and Home Assistant offers no MQTT service yet; waiting for it. For a broker of your own set mqtt_server."
    fi
    waited=$((waited + 5))
    sleep 5
  done
  bashio::log.info "mqtt_server empty; using the Home Assistant MQTT service."
  MTEC_MQTT_SERVER="$(bashio::services 'mqtt' 'host')"
  MTEC_MQTT_PORT="$(bashio::services 'mqtt' 'port')"
  MTEC_MQTT_LOGIN="$(bashio::services 'mqtt' 'username')"
  MTEC_MQTT_PASSWORD="$(bashio::services 'mqtt' 'password')"
  export MTEC_MQTT_SERVER MTEC_MQTT_PORT MTEC_MQTT_LOGIN MTEC_MQTT_PASSWORD
fi

# --- MQTT TLS ---
# mqtt_tls switches to tls:// for an explicit mqtt_server; the auto-detected
# Home Assistant MQTT service turns it on by itself when it reports ssl.
# mqtt_tls_ca / mqtt_tls_insecure apply to either broker. A CA file belongs in
# /ssl or /share (both mapped read-only). Setting both is refused by the
# daemon's config validation, so it is not second-guessed here.
if bashio::config.true 'mqtt_tls'; then
  export MTEC_MQTT_TLS=true
elif ! bashio::config.has_value 'mqtt_server' \
  && bashio::services.available 'mqtt' \
  && [[ "$(bashio::services 'mqtt' 'ssl')" == "true" ]]; then
  bashio::log.info "The Home Assistant MQTT service reports TLS; connecting via tls://."
  export MTEC_MQTT_TLS=true
fi
if bashio::config.true 'mqtt_tls_insecure'; then
  bashio::log.warning "mqtt_tls_insecure is on: the broker certificate is NOT verified. Prefer mqtt_tls_ca."
  export MTEC_MQTT_TLS_INSECURE=true
fi
if bashio::config.has_value 'mqtt_tls_ca'; then
  MTEC_MQTT_TLS_CA="$(bashio::config 'mqtt_tls_ca')"
  export MTEC_MQTT_TLS_CA
fi

MTEC_MQTT_TOPIC="$(bashio::config 'mqtt_topic')"
export MTEC_MQTT_TOPIC

# --- mqtt-smarthome maintenance topics ---
MTEC_MQTT_MAINTENANCE="$(bashio::config 'mqtt_maintenance')"
MTEC_MQTT_STATS_INTERVAL="$(bashio::config 'mqtt_stats_interval')"
export MTEC_MQTT_MAINTENANCE MTEC_MQTT_STATS_INTERVAL
# The add-on container looks supervised to the daemon's detection, but a
# clean exit stops an add-on rather than restarting it, so the MQTT restart
# command would be a stop. Refuse it; restart the add-on from Home Assistant.
export MTEC_SUPERVISED=0

# --- Home Assistant discovery ---
MTEC_HASS_ENABLE="$(bashio::config 'hass_enable')"
MTEC_HASS_UNIQUE_ID_INCLUDE_SERIAL="$(bashio::config 'hass_unique_id_include_serial')"
export MTEC_HASS_ENABLE MTEC_HASS_UNIQUE_ID_INCLUDE_SERIAL
# Optional birth topic — only when set, so an empty field keeps Home
# Assistant's default (homeassistant/status).
if bashio::config.has_value 'hass_birth_topic'; then
  MTEC_HASS_BIRTH_TOPIC="$(bashio::config 'hass_birth_topic')"
  export MTEC_HASS_BIRTH_TOPIC
fi

# Optional device name — only export when set so an empty field keeps the
# generic device identity instead of overriding it with a blank name.
if bashio::config.has_value 'device_name'; then
  MTEC_DEVICE_NAME="$(bashio::config 'device_name')"
  export MTEC_DEVICE_NAME
fi

# --- Charge / discharge "active" switch fallback values ---
MTEC_CHARGE_ACTIVE_VALUE="$(bashio::config 'charge_active_value')"
MTEC_DISCHARGE_ACTIVE_VALUE="$(bashio::config 'discharge_active_value')"
export MTEC_CHARGE_ACTIVE_VALUE MTEC_DISCHARGE_ACTIVE_VALUE

# --- evcc profile (docs/evcc.md) ---
if bashio::config.true 'evcc_enable'; then
  export MTEC_EVCC_ENABLE=true
fi
if bashio::config.has_value 'evcc_batterymode_timeout'; then
  MTEC_EVCC_BATTERYMODE_TIMEOUT="$(bashio::config 'evcc_batterymode_timeout')"
  export MTEC_EVCC_BATTERYMODE_TIMEOUT
fi

# --- Misc ---
MTEC_LANGUAGE="$(bashio::config 'language')"
MTEC_DEBUG="$(bashio::config 'debug')"
export MTEC_LANGUAGE MTEC_DEBUG

# The diagnostic reports (web UI → Diagnostics) live on the add-on's /data
# volume, so they survive a restart.
export MTEC_DATA_DIR="/data"

# --- Diagnostic web UI / Ingress ---
# Bind to all interfaces on 8080 so the Supervisor's Ingress proxy can reach
# the UI (the daemon's 127.0.0.1 default is unreachable from the proxy). The
# SPA uses relative URLs, so it works behind the ingress path prefix.
MTEC_WEB_ENABLE="$(bashio::config 'web_enable')"
export MTEC_WEB_ENABLE
export MTEC_WEB_BIND="0.0.0.0:8080"
# Ingress connects from the Supervisor's address, under whatever name Home
# Assistant is opened by.
export MTEC_WEB_TRUSTED_PROXIES="172.30.32.2/32"
if bashio::config.has_value 'web_user'; then
  MTEC_WEB_USER="$(bashio::config 'web_user')"
  export MTEC_WEB_USER
fi
# Without a password the page serves Ingress only, also when its port is
# mapped. One of the two options without the other is refused by the
# daemon's config validation.
if bashio::config.has_value 'web_password'; then
  MTEC_WEB_PASSWORD="$(bashio::config 'web_password')"
  export MTEC_WEB_PASSWORD
else
  export MTEC_WEB_ALLOWED_PEERS="172.30.32.2/32"
fi

bashio::log.info "Configuration prepared; MQTT server: ${MTEC_MQTT_SERVER}:${MTEC_MQTT_PORT} (TLS: ${MTEC_MQTT_TLS:-false}), Modbus: ${MTEC_MODBUS_IP}:${MTEC_MODBUS_PORT}"
bashio::log.info "Web UI bound to ${MTEC_WEB_BIND} (served via Ingress)."

# Hand off to the daemon (becomes PID 1). registers.yaml sits in the WORKDIR
# (/app) so the daemon's catalog locator finds it.
exec /usr/bin/mtec2mqtt
