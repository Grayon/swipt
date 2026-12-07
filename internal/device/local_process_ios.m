//go:build ios && cgo

#import "local_process_ios.h"

#import <Foundation/Foundation.h>
#include <dlfcn.h>
#include <mach/mach.h>
#include <stdlib.h>
#include <string.h>
#include <sys/sysctl.h>
#include <xpc/xpc.h>

extern void goSwiptLocalSysmonSample(
    uintptr_t handle,
    uint8_t scope,
    int64_t timestamp,
    swipt_sysmon_value *values,
    size_t rows,
    size_t columns,
    double *core_loads,
    size_t core_count
);
extern void goSwiptLocalSysmonFailed(uintptr_t handle, char *message);

// libsysmon 24C5037i: requests and tables are OS objects; the with-error handler gets a
// borrowed table and a NULL error, or a NULL table and a C string; interval is milliseconds;
// rows and values are borrowed from the table.
typedef void (^sysmon_table_handler)(void *table, const char *error);

static void *(*sRequestCreateWithError)(uint64_t type, sysmon_table_handler handler);
static void (*sRequestAddAttribute)(void *request, uint64_t attribute);
static void (*sRequestSetInterval)(void *request, uint64_t interval);
static void (*sRequestExecute)(void *request);
static void (*sRequestCancel)(void *request);
static void (*sRelease)(void *object);
static uint64_t (*sTableGetCount)(void *table);
static void *(*sTableGetTimestamp)(void *table);
static void *(*sTableGetRow)(void *table, uint64_t index);
static void *(*sRowGetValue)(void *row, uint64_t attribute);

enum {
    kRequestProcess = 1,
    kRequestSystem = 2,
};

// DVTInstrumentsFoundation fills __vmSwapUsage itself with xsw_usage.xsu_used, and with 0
// when vm.swapusage fails (24C5037i 0x2671763ec).
static const uint64_t kSwapUsage = UINT64_MAX;

// DVTInstrumentsFoundation maps the sysmontap attribute names to libsysmon IDs, and to
// negative IDs for the ones it fills itself (20E247 0x1fc23b368, 0x1fc23b480; 24C5037i
// 0x267143e30, 0x267143f78).
@protocol SWDTSysmonTapSupportedAttributesClass <NSObject>
- (NSDictionary<NSString *, NSNumber *> *)localProcessAttributesMap;
- (NSDictionary<NSString *, NSNumber *> *)localSystemAttributesMap;
@end

static NSDictionary<NSString *, NSNumber *> *sProcessAttributes;
static NSDictionary<NSString *, NSNumber *> *sSystemAttributes;

static void loadSysmon(void) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{
        void *library = dlopen("/usr/lib/libsysmon.dylib", RTLD_NOW);
        struct {
            const char *name;
            void **function;
        } symbols[] = {
            {"sysmon_request_create_with_error", (void **)&sRequestCreateWithError},
            {"sysmon_request_add_attribute", (void **)&sRequestAddAttribute},
            {"sysmon_request_set_interval", (void **)&sRequestSetInterval},
            {"sysmon_request_execute", (void **)&sRequestExecute},
            {"sysmon_request_cancel", (void **)&sRequestCancel},
            {"sysmon_release", (void **)&sRelease},
            {"sysmon_table_get_count", (void **)&sTableGetCount},
            {"sysmon_table_get_timestamp", (void **)&sTableGetTimestamp},
            {"sysmon_table_get_row", (void **)&sTableGetRow},
            {"sysmon_row_get_value", (void **)&sRowGetValue},
        };
        for (size_t index = 0; index < sizeof(symbols) / sizeof(symbols[0]); index++) {
            *symbols[index].function = dlsym(library, symbols[index].name);
        }
        dlopen("/System/Library/PrivateFrameworks/DVTInstrumentsFoundation.framework/DVTInstrumentsFoundation", RTLD_NOW);
        id<SWDTSysmonTapSupportedAttributesClass> attributes = (id)NSClassFromString(@"DTSysmonTapSupportedAttributes");
        sProcessAttributes = [attributes localProcessAttributesMap];
        sSystemAttributes = [attributes localSystemAttributesMap];
    });
}

@interface SWLocalSysmon : NSObject {
@public
    uintptr_t handle;
    dispatch_queue_t queue;
    bool stopped;
    void *processRequest;
    void *systemRequest;
    NSData *processColumns;
    NSData *systemColumns;
    host_t host;
    processor_info_array_t ticks;
    mach_msg_type_number_t ticksCount;
}
@end

@implementation SWLocalSysmon
@end

static void fillValue(swipt_sysmon_value *out, xpc_object_t value) {
    if (value == nil) {
        return;
    }
    xpc_type_t type = xpc_get_type(value);
    if (type == XPC_TYPE_UINT64) {
        out->kind = SWIPT_SYSMON_UINT64;
        out->bits = xpc_uint64_get_value(value);
    } else if (type == XPC_TYPE_INT64) {
        out->kind = SWIPT_SYSMON_INT64;
        out->bits = (uint64_t)xpc_int64_get_value(value);
    } else if (type == XPC_TYPE_DOUBLE) {
        double number = xpc_double_get_value(value);
        out->kind = SWIPT_SYSMON_DOUBLE;
        memcpy(&out->bits, &number, sizeof(number));
    } else if (type == XPC_TYPE_BOOL) {
        out->kind = SWIPT_SYSMON_BOOL;
        out->bits = xpc_bool_get_value(value) ? 1 : 0;
    } else if (type == XPC_TYPE_STRING) {
        out->kind = SWIPT_SYSMON_STRING;
        out->string = xpc_string_get_string_ptr(value);
    }
}

// DVTInstrumentsFoundation inserts each processor at the front of PerCPUUsage (24C5037i
// 0x267175314).
static size_t measureCoreLoads(SWLocalSysmon *tap, double **out) {
    natural_t count = 0;
    processor_info_array_t ticks = NULL;
    mach_msg_type_number_t ticksCount = 0;
    if (host_processor_info(tap->host, PROCESSOR_CPU_LOAD_INFO, &count, &ticks, &ticksCount) != KERN_SUCCESS) {
        return 0;
    }
    processor_info_array_t previous = tap->ticks;
    mach_msg_type_number_t previousCount = tap->ticksCount;
    tap->ticks = ticks;
    tap->ticksCount = ticksCount;
    if (previous == NULL) {
        return 0;
    }
    double *loads = malloc(sizeof(double) * count);
    for (natural_t core = 0; core < count; core++) {
        const natural_t *a = (const natural_t *)previous + core * CPU_STATE_MAX;
        const natural_t *b = (const natural_t *)ticks + core * CPU_STATE_MAX;
        natural_t user = b[CPU_STATE_USER] - a[CPU_STATE_USER];
        natural_t system = b[CPU_STATE_SYSTEM] - a[CPU_STATE_SYSTEM];
        natural_t nice = b[CPU_STATE_NICE] - a[CPU_STATE_NICE];
        natural_t idle = b[CPU_STATE_IDLE] - a[CPU_STATE_IDLE];
        double busy = (double)user + (double)system + (double)nice;
        double total = busy + (double)idle;
        loads[count - 1 - core] = total == 0 ? 0 : busy / total * 100;
    }
    vm_deallocate(mach_task_self(), (vm_address_t)previous, sizeof(integer_t) * previousCount);
    *out = loads;
    return count;
}

static void deliver(SWLocalSysmon *tap, uint8_t scope, void *table, const char *error) {
    if (tap->stopped) {
        return;
    }
    if (table == NULL) {
        goSwiptLocalSysmonFailed(tap->handle, (char *)error);
        return;
    }
    @autoreleasepool {
        NSData *columnData = scope == SWIPT_SYSMON_PROCESSES ? tap->processColumns : tap->systemColumns;
        const uint64_t *columns = columnData.bytes;
        size_t columnCount = columnData.length / sizeof(uint64_t);
        size_t rows = (size_t)sTableGetCount(table);
        int64_t timestamp = xpc_date_get_value((__bridge xpc_object_t)sTableGetTimestamp(table));
        struct xsw_usage swap = {0};
        size_t swapSize = sizeof(swap);
        if (scope == SWIPT_SYSMON_SYSTEM) {
            sysctlbyname("vm.swapusage", &swap, &swapSize, NULL, 0);
        }
        swipt_sysmon_value *values = calloc(rows * columnCount, sizeof(swipt_sysmon_value));
        for (size_t row = 0; row < rows; row++) {
            void *entry = sTableGetRow(table, row);
            for (size_t column = 0; column < columnCount; column++) {
                swipt_sysmon_value *out = &values[row * columnCount + column];
                if (columns[column] == kSwapUsage) {
                    out->kind = SWIPT_SYSMON_UINT64;
                    out->bits = swap.xsu_used;
                } else if (columns[column] != 0) {
                    fillValue(out, (__bridge xpc_object_t)sRowGetValue(entry, columns[column]));
                }
            }
        }
        double *loads = NULL;
        size_t coreCount = scope == SWIPT_SYSMON_SYSTEM ? measureCoreLoads(tap, &loads) : 0;
        goSwiptLocalSysmonSample(tap->handle, scope, timestamp, values, rows, columnCount, loads, coreCount);
        free(loads);
        free(values);
    }
}

static void *startRequest(SWLocalSysmon *tap, uint8_t scope, uint64_t type, NSData *columns, uint64_t interval) {
    void *request = sRequestCreateWithError(type, ^(void *table, const char *error) {
        dispatch_sync(tap->queue, ^{
            deliver(tap, scope, table, error);
        });
    });
    const uint64_t *identifiers = columns.bytes;
    for (size_t index = 0; index < columns.length / sizeof(uint64_t); index++) {
        if (identifiers[index] != 0 && identifiers[index] != kSwapUsage) {
            sRequestAddAttribute(request, identifiers[index]);
        }
    }
    sRequestSetInterval(request, interval);
    return request;
}

static NSData *resolveColumns(NSDictionary<NSString *, NSNumber *> *attributes, const char *const *names, size_t count) {
    NSMutableData *columns = [NSMutableData dataWithLength:sizeof(uint64_t) * count];
    uint64_t *identifiers = columns.mutableBytes;
    for (size_t index = 0; index < count; index++) {
        if (attributes == sSystemAttributes && strcmp(names[index], "__vmSwapUsage") == 0) {
            identifiers[index] = kSwapUsage;
            continue;
        }
        int64_t identifier = attributes[@(names[index])].longLongValue;
        identifiers[index] = identifier > 0 ? (uint64_t)identifier : 0;
    }
    return columns;
}

void *swipt_local_sysmon_start(
    uintptr_t handle,
    uint64_t interval_ms,
    const char *const *process_attributes,
    size_t process_count,
    const char *const *system_attributes,
    size_t system_count
) {
    loadSysmon();
    @autoreleasepool {
        SWLocalSysmon *tap = [SWLocalSysmon new];
        tap->handle = handle;
        tap->queue = dispatch_queue_create("io.nekohasekai.swipt.sysmon", DISPATCH_QUEUE_SERIAL);
        tap->host = mach_host_self();
        tap->processColumns = resolveColumns(sProcessAttributes, process_attributes, process_count);
        tap->systemColumns = resolveColumns(sSystemAttributes, system_attributes, system_count);
        tap->processRequest = startRequest(tap, SWIPT_SYSMON_PROCESSES, kRequestProcess, tap->processColumns, interval_ms);
        tap->systemRequest = startRequest(tap, SWIPT_SYSMON_SYSTEM, kRequestSystem, tap->systemColumns, interval_ms);
        sRequestAddAttribute(tap->systemRequest, sSystemAttributes[@"physMemSize"].unsignedLongLongValue);
        sRequestExecute(tap->processRequest);
        sRequestExecute(tap->systemRequest);
        return (__bridge_retained void *)tap;
    }
}

void swipt_local_sysmon_stop(void *pointer) {
    SWLocalSysmon *tap = (__bridge_transfer SWLocalSysmon *)pointer;
    dispatch_sync(tap->queue, ^{
        tap->stopped = true;
    });
    sRequestCancel(tap->processRequest);
    sRequestCancel(tap->systemRequest);
    sRelease(tap->processRequest);
    sRelease(tap->systemRequest);
    mach_port_deallocate(mach_task_self(), tap->host);
    if (tap->ticks != NULL) {
        vm_deallocate(mach_task_self(), (vm_address_t)tap->ticks, sizeof(integer_t) * tap->ticksCount);
    }
}
