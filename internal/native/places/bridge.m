#import <Contacts/Contacts.h>
#import <CoreLocation/CoreLocation.h>
#import <Foundation/Foundation.h>
#import <MapKit/MapKit.h>
#include <stdatomic.h>
#include "bridge.h"

// The address properties that replace MKPlacemark's need macOS 26, and this runs on 14.
#pragma clang diagnostic ignored "-Wdeprecated-declarations"

static NSString *joined(NSArray *parts) { return [parts componentsJoinedByString:@" "]; }

static NSDictionary *placeDict(MKMapItem *m) {
	MKPlacemark *p = m.placemark;
	CLLocationCoordinate2D at = p.coordinate;
	if (!CLLocationCoordinate2DIsValid(at)) return nil;
	double radius = [p.region isKindOfClass:CLCircularRegion.class] ? ((CLCircularRegion *)p.region).radius : 0;
	return @{@"name": m.name ?: @"", @"address": p.title ?: @"", @"latitude": @(at.latitude), @"longitude": @(at.longitude),
		@"radius": @(isfinite(radius) ? radius : 0), @"interest": m.pointOfInterestCategory ? @YES : @NO, @"number": p.subThoroughfare ?: @"",
		@"town": p.locality ?: @"", @"postalCode": p.postalCode ?: @"",
		@"region": joined(@[p.subLocality ?: @"", p.subAdministrativeArea ?: @"", p.administrativeArea ?: @"", p.country ?: @"", p.ISOcountryCode ?: @""])};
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

static char *jsonOf(NSDictionary *reply) {
	NSData *out = [NSJSONSerialization dataWithJSONObject:reply options:0 error:nil];
	return out ? strdup([[NSString alloc] initWithData:out encoding:NSUTF8StringEncoding].UTF8String) : strdup("{\"error\":\"unreadable\"}");
}

char *places_find(const char *query, double seconds) {
	@autoreleasepool {
		NSString *q = @(query);
		dispatch_semaphore_t done = dispatch_semaphore_create(0);
		__block NSDictionary *reply = nil;
		__block atomic_bool late = false;
		void (^finish)(NSArray *, NSError *) = ^(NSArray *items, NSError *err) {
			// An exception here would end the process: this runs on the main thread.
			@try {
				reply = answer(items, err);
			} @catch (NSException *ex) {
				reply = @{@"error": @"unreadable"};
			}
			dispatch_semaphore_signal(done);
		};
		// MapKit answers on the main thread, whose loop osa.RunMain runs. It uses no location of this Mac, so it asks for none.
		dispatch_async(dispatch_get_main_queue(), ^{
			if (late) return;
			@try {
				MKLocalSearch *search = [[MKLocalSearch alloc] initWithRequest:[[MKLocalSearchRequest alloc] initWithNaturalLanguageQuery:q]];
				[search startWithCompletionHandler:^(MKLocalSearchResponse *found, NSError *err) { finish(found.mapItems, err); }];
			} @catch (NSException *ex) {
				finish(nil, [NSError errorWithDomain:ex.name code:0 userInfo:nil]);
			}
		});
		if (dispatch_semaphore_wait(done, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(seconds * NSEC_PER_SEC))) != 0) {
			late = true;
			return strdup("{\"error\":\"late\"}");
		}
		return jsonOf(reply);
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
