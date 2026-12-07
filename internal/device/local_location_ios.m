//go:build ios && cgo

#import "local_location_ios.h"

#import <CoreLocation/CoreLocation.h>
#import <Foundation/Foundation.h>

@protocol SWCLSimulationManager <NSObject>
- (void)stopLocationSimulation;
- (void)clearSimulatedLocations;
- (void)appendSimulatedLocation:(CLLocation *)location;
- (void)flush;
- (void)startLocationSimulation;
@end

void *swipt_local_location_create(void) {
    return (__bridge_retained void *)[[NSClassFromString(@"CLSimulationManager") alloc] init];
}

void swipt_local_location_set(void *manager, double latitude, double longitude) {
    @autoreleasepool {
        id<SWCLSimulationManager> simulation = (__bridge id<SWCLSimulationManager>)manager;
        [simulation stopLocationSimulation];
        [simulation clearSimulatedLocations];
        [simulation appendSimulatedLocation:[[CLLocation alloc] initWithLatitude:latitude longitude:longitude]];
        [simulation flush];
        [simulation startLocationSimulation];
    }
}

void swipt_local_location_destroy(void *manager) {
    @autoreleasepool {
        id<SWCLSimulationManager> simulation = CFBridgingRelease(manager);
        [simulation stopLocationSimulation];
        [simulation clearSimulatedLocations];
        [simulation flush];
    }
}
