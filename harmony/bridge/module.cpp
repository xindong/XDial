#include <napi/native_api.h>
#include <cmath>
#include <cstdint>
#include <cstdlib>
#include <memory>
#include <string>
#include "libxdialcore.h"

namespace {
// Upper bound for a JSON request or snapshot from ArkTS; rejects runaway input
// before copying it across the C ABI.
constexpr size_t kMaxTextBytes = 64 * 1024;

napi_value Fail(napi_env env, const char *message) {
    napi_throw_error(env, nullptr, message);
    return nullptr;
}

napi_value Number(napi_env env, uint32_t value) {
    napi_value out;
    if (napi_create_uint32(env, value, &out) != napi_ok) return Fail(env, "cannot create number");
    return out;
}

// Copy and free a string returned by the Go core.
bool Take(char *raw, std::string *out) {
    if (!raw) return false;
    *out = raw;
    std::free(raw);
    return true;
}

napi_value Throw(napi_env env, char *raw) {
    std::string message;
    Take(raw, &message);
    return Fail(env, message.c_str());
}

// Read exactly `count` arguments; the first is always a core handle.
bool Arguments(napi_env env, napi_callback_info info, size_t count, napi_value *args, uint32_t *id) {
    size_t argc = 3;
    napi_value all[3];
    double value;
    if (napi_get_cb_info(env, info, &argc, all, nullptr, nullptr) != napi_ok || argc != count ||
        napi_get_value_double(env, all[0], &value) != napi_ok ||
        !(value >= 1 && value <= UINT32_MAX && value == std::floor(value))) {
        return false;
    }
    for (size_t i = 0; i < count; i++) args[i] = all[i];
    *id = static_cast<uint32_t>(value);
    return true;
}

bool Text(napi_env env, napi_value value, std::string *out, size_t limit = kMaxTextBytes) {
    size_t size;
    if (napi_get_value_string_utf8(env, value, nullptr, 0, &size) != napi_ok || size > limit) return false;
    out->assign(size, '\0');
    return napi_get_value_string_utf8(env, value, out->data(), size + 1, &size) == napi_ok &&
           out->find('\0') == std::string::npos;
}

napi_value Create(napi_env env, napi_callback_info info) {
    size_t argc = 4;
    napi_value args[4];
    std::string version, systemVersion, deviceType;
    if (napi_get_cb_info(env, info, &argc, args, nullptr, nullptr) != napi_ok || argc != 3 ||
        !Text(env, args[0], &version) || !Text(env, args[1], &systemVersion) || !Text(env, args[2], &deviceType)) {
        return Fail(env, "invalid client identity");
    }
    return Number(env, XDialCreate(version.data(), systemVersion.data(), deviceType.data()));
}

napi_value Network(napi_env env, napi_callback_info info) {
    napi_value args[2];
    uint32_t id, index = 0;
    std::string raw;
    if (!Arguments(env, info, 2, args, &id)) return Fail(env, "invalid core arguments");
    if (!Text(env, args[1], &raw)) return Fail(env, "invalid network snapshot");
    if (char *error = XDialNetwork(id, raw.data(), &index)) return Throw(env, error);
    return Number(env, index);
}

napi_value Traffic(napi_env env, napi_callback_info info) {
    napi_value args[1], out;
    uint32_t id;
    std::string totals;
    if (!Arguments(env, info, 1, args, &id)) return Fail(env, "invalid core arguments");
    if (!Take(XDialTraffic(id), &totals)) return Fail(env, "invalid core handle");
    if (napi_create_string_utf8(env, totals.c_str(), totals.size(), &out) != napi_ok)
        return Fail(env, "cannot return traffic");
    return out;
}

// Core transactions can block for seconds while the engine compiles,
// starts or stops. Run them on a Node-API worker so the extension's ArkTS
// thread keeps handling lifecycle callbacks such as onDestroy.
enum class Kind { Prepare, Start, Release, Recover, Select, ProbeEgress, ProbeCountry };

struct Task {
    napi_async_work work = nullptr;
    napi_deferred deferred = nullptr;
    Kind kind = Kind::Prepare;
    uint32_t id = 0;
    int fd = 0;
    int selection = 0;
    std::string request;
    bool allowRecovery = true;
    bool failed = false;
    std::string error, result;
};

void Execute(napi_env, void *data) {
    auto task = static_cast<Task *>(data);
    if (task->kind == Kind::Start) {
        task->failed = Take(XDialStart(task->id, task->fd), &task->error);
        return;
    }
    if (task->kind == Kind::Release) {
        task->failed = Take(XDialRelease(task->id), &task->error);
        return;
    }
    if (task->kind == Kind::Select) {
        task->failed = Take(XDialSelectScenario(task->id, task->selection, task->request.data()), &task->error);
        return;
    }
    char *spec = nullptr;
    if (task->kind == Kind::ProbeCountry) {
        task->failed = Take(XDialProbeCountry(task->id, &spec), &task->error);
        Take(spec, &task->result);
        return;
    }
    if (task->kind == Kind::ProbeEgress) {
        task->failed = Take(XDialProbeEgress(task->id, &spec), &task->error);
        Take(spec, &task->result);
        return;
    }
    if (task->kind == Kind::Recover) {
        task->failed = Take(XDialRecover(task->id, task->allowRecovery, &spec), &task->error);
        Take(spec, &task->result);
        return;
    }
    task->failed = Take(XDialPrepare(task->id, task->request.data(), &spec), &task->error);
    Take(spec, &task->result);
}

void Settle(napi_env env, napi_deferred deferred, bool ok, const std::string &text) {
    napi_value value = nullptr, message;
    if (ok) {
        if (napi_create_string_utf8(env, text.c_str(), text.size(), &value) == napi_ok) {
            napi_resolve_deferred(env, deferred, value);
            return;
        }
    } else if (napi_create_string_utf8(env, text.c_str(), text.size(), &message) == napi_ok &&
               napi_create_error(env, nullptr, message, &value) == napi_ok) {
        napi_reject_deferred(env, deferred, value);
        return;
    }
    napi_get_undefined(env, &value);
    napi_reject_deferred(env, deferred, value);
}

void Complete(napi_env env, napi_status status, void *data) {
    std::unique_ptr<Task> task(static_cast<Task *>(data));
    napi_delete_async_work(env, task->work);
    if (status != napi_ok) {
        Settle(env, task->deferred, false, "core call cancelled");
    } else if (task->failed) {
        Settle(env, task->deferred, false, task->error);
    } else if (task->kind != Kind::Prepare && task->kind != Kind::Recover && task->kind != Kind::ProbeEgress && task->kind != Kind::ProbeCountry) {
        napi_value done;
        napi_get_undefined(env, &done);
        napi_resolve_deferred(env, task->deferred, done);
    } else {
        Settle(env, task->deferred, true, task->result);
    }
}

napi_value Queue(napi_env env, std::unique_ptr<Task> task, const char *name) {
    napi_value resource, promise;
    if (napi_create_string_utf8(env, name, NAPI_AUTO_LENGTH, &resource) != napi_ok ||
        napi_create_async_work(env, nullptr, resource, Execute, Complete, task.get(), &task->work) != napi_ok) {
        return Fail(env, "cannot schedule core call");
    }
    if (napi_create_promise(env, &task->deferred, &promise) != napi_ok) {
        napi_delete_async_work(env, task->work);
        return Fail(env, "cannot schedule core call");
    }
    if (napi_queue_async_work(env, task->work) != napi_ok) {
        napi_delete_async_work(env, task->work);
        Settle(env, task->deferred, false, "cannot schedule core call");
        return promise;
    }
    task.release();  // Complete owns it.
    return promise;
}

// Resolves with the system TUN parameters as JSON.
napi_value Prepare(napi_env env, napi_callback_info info) {
    napi_value args[2];
    auto task = std::make_unique<Task>();
    if (!Arguments(env, info, 2, args, &task->id)) return Fail(env, "invalid core arguments");
    if (!Text(env, args[1], &task->request, 7 * kMaxTextBytes)) return Fail(env, "invalid VPN request");
    return Queue(env, std::move(task), "XDialPrepare");
}

napi_value Start(napi_env env, napi_callback_info info) {
    napi_value args[2];
    double fd;
    auto task = std::make_unique<Task>();
    if (!Arguments(env, info, 2, args, &task->id)) return Fail(env, "invalid core arguments");
    if (napi_get_value_double(env, args[1], &fd) != napi_ok || !(fd > 0 && fd <= INT32_MAX && fd == std::floor(fd)))
        return Fail(env, "invalid TUN fd");
    task->kind = Kind::Start;
    task->fd = static_cast<int>(fd);
    return Queue(env, std::move(task), "XDialStart");
}

napi_value ProbeEgress(napi_env env, napi_callback_info info) {
    napi_value args[1];
    auto task = std::make_unique<Task>();
    if (!Arguments(env, info, 1, args, &task->id)) return Fail(env, "invalid core arguments");
    task->kind = Kind::ProbeEgress;
    return Queue(env, std::move(task), "XDialProbeEgress");
}

napi_value ProbeCountry(napi_env env, napi_callback_info info) {
    napi_value args[1];
    auto task = std::make_unique<Task>();
    if (!Arguments(env, info, 1, args, &task->id)) return Fail(env, "invalid core arguments");
    task->kind = Kind::ProbeCountry;
    return Queue(env, std::move(task), "XDialProbeCountry");
}

napi_value Recover(napi_env env, napi_callback_info info) {
    napi_value args[2];
    auto task = std::make_unique<Task>();
    if (!Arguments(env, info, 2, args, &task->id) ||
        napi_get_value_bool(env, args[1], &task->allowRecovery) != napi_ok)
        return Fail(env, "invalid recovery arguments");
    task->kind = Kind::Recover;
    return Queue(env, std::move(task), "XDialRecover");
}

napi_value SelectScenario(napi_env env, napi_callback_info info) {
    napi_value args[3];
    double index;
    auto task = std::make_unique<Task>();
    if (!Arguments(env, info, 2, args, &task->id) &&
        (!Arguments(env, info, 3, args, &task->id) || !Text(env, args[2], &task->request)))
        return Fail(env, "invalid core arguments");
    if (napi_get_value_double(env, args[1], &index) != napi_ok ||
        !(index >= 1 && index <= INT32_MAX && index == std::floor(index)))
        return Fail(env, "invalid scenario");
    task->kind = Kind::Select;
    task->selection = static_cast<int>(index);
    return Queue(env, std::move(task), "XDialSelectScenario");
}

// Resolves once the core has stopped, so the caller may then destroy the TUN.
napi_value Release(napi_env env, napi_callback_info info) {
    napi_value args[1];
    auto task = std::make_unique<Task>();
    if (!Arguments(env, info, 1, args, &task->id)) return Fail(env, "invalid core arguments");
    task->kind = Kind::Release;
    return Queue(env, std::move(task), "XDialRelease");
}

#ifdef XDIAL_DEVICE_TEST
// Called only from an ArkTS task pool worker in the separate acceptance build.
napi_value Verify(napi_env env, napi_callback_info info) {
    napi_value arg;
    size_t argc = 1;
    std::string raw;
    if (napi_get_cb_info(env, info, &argc, &arg, nullptr, nullptr) != napi_ok || argc != 1 || !Text(env, arg, &raw))
        return Fail(env, "invalid device snapshot");
    if (char *error = XDialVerify(raw.data())) return Throw(env, error);
    return Number(env, 0);
}
#endif

template <char *(*validate)(char *)>
napi_value Validate(napi_env env, napi_callback_info info) {
    napi_value arg;
    size_t argc = 1, size;
    if (napi_get_cb_info(env, info, &argc, &arg, nullptr, nullptr) != napi_ok || !argc ||
        napi_get_value_string_utf8(env, arg, nullptr, 0, &size) != napi_ok || size > kMaxTextBytes)
        return Fail(env, "invalid input");
    std::string raw(size, '\0');
    if (napi_get_value_string_utf8(env, arg, raw.data(), size + 1, &size) != napi_ok ||
        raw.find('\0') != std::string::npos) return Fail(env, "invalid encoding");
    char *error = validate(raw.data());
    if (error) {
        Fail(env, error);
        std::free(error);
        return nullptr;
    }
    return Number(env, 0);
}

napi_value Document(napi_env env, napi_callback_info info) {
    napi_value args[5], out;
    size_t argc = 5;
    double selection;
    if (napi_get_cb_info(env, info, &argc, args, nullptr, nullptr) != napi_ok || argc != 4 ||
        napi_get_value_double(env, args[3], &selection) != napi_ok ||
        !(selection >= 0 && selection <= INT32_MAX && selection == std::floor(selection)))
        return Fail(env, "invalid document request");
    std::string values[3];
    for (size_t i = 0; i < 3; ++i) {
        size_t size;
        if (napi_get_value_string_utf8(env, args[i], nullptr, 0, &size) != napi_ok || size > (i == 2 && (values[1] == "offline_import" || values[1] == "seed_rules") ? 1500000 : kMaxTextBytes))
            return Fail(env, "invalid document size");
        values[i].resize(size);
        if (napi_get_value_string_utf8(env, args[i], values[i].data(), size + 1, &size) != napi_ok ||
            values[i].find('\0') != std::string::npos) return Fail(env, "invalid document encoding");
    }
    char *result = XDialDocument(values[0].data(), values[1].data(), values[2].data(), selection);
    if (!result) return Fail(env, "document action failed");
    auto status = napi_create_string_utf8(env, result, NAPI_AUTO_LENGTH, &out);
    std::free(result);
    return status == napi_ok ? out : Fail(env, "cannot return document");
}

napi_value Init(napi_env env, napi_value exports) {
    napi_property_descriptor methods[] = {
#ifdef XDIAL_DEVICE_TEST
        {"verify", nullptr, Verify, nullptr, nullptr, nullptr, napi_default, nullptr},
#endif
        {"create", nullptr, Create, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"release", nullptr, Release, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"prepare", nullptr, Prepare, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"start", nullptr, Start, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"recover", nullptr, Recover, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"document", nullptr, Document, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"validateProfile", nullptr, Validate<XDialValidateProfile>, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"selectScenario", nullptr, SelectScenario, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"probeCountry", nullptr, ProbeCountry, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"probeEgress", nullptr, ProbeEgress, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"traffic", nullptr, Traffic, nullptr, nullptr, nullptr, napi_default, nullptr},
        {"network", nullptr, Network, nullptr, nullptr, nullptr, napi_default, nullptr},
    };
    if (napi_define_properties(env, exports, sizeof(methods) / sizeof(*methods), methods) != napi_ok)
        return Fail(env, "cannot register XDial");
    return exports;
}
napi_module module = {1, 0, nullptr, Init, "xdialbridge", nullptr, {nullptr}};
}

extern "C" __attribute__((constructor)) void RegisterXDial() {
    napi_module_register(&module);
}
