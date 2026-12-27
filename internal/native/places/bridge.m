#import <Contacts/Contacts.h>
#import <CoreLocation/CoreLocation.h>
#import <Foundation/Foundation.h>
#import <MapKit/MapKit.h>
#include <stdatomic.h>
#include "bridge.h"

// The address properties that replace MKPlacemark's need macOS 26, and this runs on 14.
#pragma clang diagnostic ignored "-Wdeprecated-declarations"

static NSDictionary *placeDict(MKMapItem *m) {
	MKPlacemark *p = m.placemark;
	CLLocationCoordinate2D at = p.coordinate;
	if (!CLLocationCoordinate2DIsValid(at)) return nil;
	double radius = [p.region isKindOfClass:CLCircularRegion.class] ? ((CLCircularRegion *)p.region).radius : 0;
	return @{@"name": m.name ?: @"", @"address": p.title ?: @"", @"latitude": @(at.latitude), @"longitude": @(at.longitude),
		@"radius": @(isfinite(radius) ? radius : 0), @"interest": m.pointOfInterestCategory ? @YES : @NO, @"number": p.subThoroughfare ?: @"",
		@"town": p.locality ?: @"", @"postalCode": p.postalCode ?: @"",
		@"regions": @[p.subLocality ?: @"", p.subAdministrativeArea ?: @"", p.administrativeArea ?: @"", p.country ?: @"", p.ISOcountryCode ?: @""]};
}

static NSDictionary *answer(NSArray<MKMapItem *> *items, NSError *err) {
	BOOL maps = [err.domain isEqualToString:MKErrorDomain];
	if (maps && err.code == MKErrorLoadingThrottled) return @{@"error": @"busy"};
	if (err && !(maps && err.code == MKErrorPlacemarkNotFound)) return @{@"error": @"unreachable"};
	NSMutableArray *out = [NSMutableArray new];
	for (MKMapItem *m in items) {
		NSDictionary *d = placeDict(m);
		if (d) [out addObject:d];
	}
	return @{@"places": out};
}

static NSDictionary *spot(CLPlacemark *p, NSError *err) {
	BOOL location = [err.domain isEqualToString:kCLErrorDomain];
	if (location && err.code == kCLErrorNetwork) return @{@"error": @"network"};
	if (err && !(location && err.code == kCLErrorGeocodeFoundNoResult)) return @{@"error": @"unreachable"};
	return @{@"spot": @{@"name": p.name ?: @"", @"number": p.subThoroughfare ?: @"", @"street": p.thoroughfare ?: @"",
		@"town": p.locality ?: @"", @"areas": p.areasOfInterest ?: @[]}};
}

static char *jsonOf(NSDictionary *reply) {
	NSData *out = [NSJSONSerialization dataWithJSONObject:reply options:0 error:nil];
	return out ? strdup([[NSString alloc] initWithData:out encoding:NSUTF8StringEncoding].UTF8String) : strdup("{\"error\":\"unreadable\"}");
}

// finish ends a lookup with the reply that build makes.
typedef void (^Finish)(NSDictionary *(^build)(void));

// ask runs start on the main thread and waits at most the given seconds for it to finish.
static char *ask(double seconds, void (^start)(Finish)) {
	dispatch_semaphore_t done = dispatch_semaphore_create(0);
	__block NSDictionary *reply = nil;
	__block atomic_bool late = false;
	Finish finish = ^(NSDictionary *(^build)(void)) {
		// An exception here would end the process: this runs on the main thread.
		@try {
			reply = build();
		} @catch (NSException *ex) {
			reply = @{@"error": @"unreadable"};
		}
		dispatch_semaphore_signal(done);
	};
	// Apple answers on the main thread, whose loop osa.RunMain runs. Neither lookup uses the location of this Mac, so none asks for it.
	dispatch_async(dispatch_get_main_queue(), ^{
		if (late) return;
		@try {
			start(finish);
		} @catch (NSException *ex) {
			finish(^{ return @{@"error": @"unreachable"}; });
		}
	});
	if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(seconds * NSEC_PER_SEC))) != 0) {
		late = true;
		return strdup("{\"error\":\"late\"}");
	}
	return jsonOf(reply);
}

char *places_find(const char *query, double seconds) {
	@autoreleasepool {
		NSString *q = @(query);
		return ask(seconds, ^(Finish finish) {
			MKLocalSearch *search = [[MKLocalSearch alloc] initWithRequest:[[MKLocalSearchRequest alloc] initWithNaturalLanguageQuery:q]];
			[search startWithCompletionHandler:^(MKLocalSearchResponse *found, NSError *err) {
				finish(^{ return answer(found.mapItems, err); });
			}];
		});
	}
}

char *places_reverse(double latitude, double longitude, double seconds) {
	@autoreleasepool {
		CLLocation *at = [[CLLocation alloc] initWithLatitude:latitude longitude:longitude];
		return ask(seconds, ^(Finish finish) {
			__block CLGeocoder *geocoder = [CLGeocoder new];
			[geocoder reverseGeocodeLocation:at completionHandler:^(NSArray<CLPlacemark *> *found, NSError *err) {
				geocoder = nil; // held until here, or the lookup may end with it
				finish(^{ return spot(found.firstObject, err); });
			}];
		});
	}
}

char *places_example(void) {
	@autoreleasepool {
		CNMutablePostalAddress *a = [CNMutablePostalAddress new];
		a.street = @"5 Avenue Anatole France";
		a.city = @"Paris";
		a.postalCode = @"75007";
		a.country = @"France";
		MKMapItem *m = [[MKMapItem alloc] initWithPlacemark:[[MKPlacemark alloc] initWithCoordinate:CLLocationCoordinate2DMake(48.8583, 2.2945) postalAddress:a]];
		m.name = @"Eiffel Tower";
		m.pointOfInterestCategory = MKPointOfInterestCategoryMuseum;
		return jsonOf(answer(@[m], nil));
	}
}

char *places_reverse_example(int code) {
	@autoreleasepool {
		if (code >= 0) return jsonOf(spot(nil, [NSError errorWithDomain:kCLErrorDomain code:code userInfo:nil]));
		CNMutablePostalAddress *a = [CNMutablePostalAddress new];
		a.street = @"12 Example Street";
		a.city = @"Springfield";
		return jsonOf(spot([[MKPlacemark alloc] initWithCoordinate:CLLocationCoordinate2DMake(10, 20) postalAddress:a], nil));
	}
}
