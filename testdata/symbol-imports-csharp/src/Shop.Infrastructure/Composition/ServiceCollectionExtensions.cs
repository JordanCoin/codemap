using Microsoft.Extensions.DependencyInjection;
using Shop.Domain.Events;
using Shop.Infrastructure.Messaging;
using Shop.Infrastructure.Persistence;
using Shop.Infrastructure.Pricing;

namespace Shop.Infrastructure.Composition;

public static class ServiceCollectionExtensions
{
    public static IServiceCollection AddShop(this IServiceCollection services) => services
        .AddSingleton<IOrderRepository, InMemoryOrderRepository>()
        .AddSingleton<IDiscountPolicy, LoyaltyDiscount>()
        .AddSingleton<IDiscountPolicy, SeasonalDiscount>()
        .AddSingleton(typeof(IEventHandler<OrderPlaced>), typeof(EmailOnOrderPlaced));
}
